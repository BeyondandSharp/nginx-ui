package analytic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/upstream"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/net"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

type NodeInfo struct {
	NodeRuntimeInfo version.RuntimeInfo `json:"node_runtime_info"`
	Version         string              `json:"version"`
	CPUNum          int                 `json:"cpu_num"`
	MemoryTotal     string              `json:"memory_total"`
	DiskTotal       string              `json:"disk_total"`
	// Kind and Capabilities describe a minimal runtime agent. They are empty
	// for a full peer, whose capabilities are implicitly the complete API.
	Kind           string   `json:"kind,omitempty"`
	AgentVersion   string   `json:"agent_version,omitempty"`
	RuntimeVersion string   `json:"runtime_version,omitempty"`
	Capabilities   []string `json:"capabilities,omitempty"`
}

type NodeStat struct {
	AvgLoad           *load.AvgStat               `json:"avg_load"`
	CPUPercent        float64                     `json:"cpu_percent"`
	MemoryPercent     float64                     `json:"memory_percent"`
	DiskPercent       float64                     `json:"disk_percent"`
	Network           net.IOCountersStat          `json:"network"`
	Status            bool                        `json:"status"`
	ResponseAt        time.Time                   `json:"response_at"`
	UpstreamStatusMap map[string]*upstream.Status `json:"upstream_status_map"`
}

type NodeConnectionErrorCode string

const NodeConnectionErrorClockSkew NodeConnectionErrorCode = "clock_skew"

type Node struct {
	*model.Node
	NodeStat
	NodeInfo
	ConnectionError     string                  `json:"connection_error,omitempty"`
	ConnectionErrorCode NodeConnectionErrorCode `json:"connection_error_code,omitempty"`
	ConnectionErrorAt   *time.Time              `json:"connection_error_at,omitempty"`
}

var nodeMapMu sync.RWMutex

type TNodeMap map[uint64]*Node

var NodeMap TNodeMap

func init() {
	NodeMap = make(TNodeMap)
}

func cloneNode(n *Node) *Node {
	if n == nil {
		return nil
	}

	cloned := *n

	if n.Node != nil {
		nodeCopy := *n.Node
		cloned.Node = &nodeCopy
	}

	if n.UpstreamStatusMap != nil {
		upstreams := make(map[string]*upstream.Status, len(n.UpstreamStatusMap))
		for key, status := range n.UpstreamStatusMap {
			if status == nil {
				upstreams[key] = nil
				continue
			}
			statusCopy := *status
			upstreams[key] = &statusCopy
		}
		cloned.UpstreamStatusMap = upstreams
	}

	return &cloned
}

func SnapshotNodeMap() TNodeMap {
	nodeMapMu.RLock()
	defer nodeMapMu.RUnlock()

	snapshot := make(TNodeMap, len(NodeMap))
	for id, node := range NodeMap {
		snapshot[id] = cloneNode(node)
	}

	return snapshot
}

// ReplaceNodeMap installs a node status snapshot computed by another process.
// The nodes controller artifact receives the core's live snapshot with each
// dispatch because the analytic poller belongs to the core process; restoring
// it keeps the node list and detail responses rendering the same live status
// the in-core handlers produced.
func ReplaceNodeMap(snapshot TNodeMap) {
	nodeMapMu.Lock()
	defer nodeMapMu.Unlock()
	if snapshot == nil {
		snapshot = make(TNodeMap)
	}
	NodeMap = snapshot
}

func GetNode(node *model.Node) (n *Node) {
	if node == nil {
		// this should never happen
		logger.Error("node is nil")
		return
	}
	if !node.Enabled {
		return &Node{
			Node: node,
		}
	}
	nodeMapMu.RLock()
	cached, ok := NodeMap[node.ID]
	nodeMapMu.RUnlock()
	if !ok || cached == nil {
		return &Node{
			Node: node,
		}
	}

	cloned := cloneNode(cached)
	if cloned == nil {
		return &Node{
			Node: node,
		}
	}
	cloned.Node = node
	return cloned
}

func InitNode(ctx context.Context, node *model.Node) (n *Node, err error) {
	n = &Node{
		Node: node,
	}
	if node.Kind == model.NodeKindRuntime {
		return initRuntimeNode(ctx, node)
	}

	u, err := url.JoinPath(node.URL, "/api/node")
	if err != nil {
		return
	}

	client, err := nodeauth.NewHTTPClient(node, 10*time.Second)
	if err != nil {
		return
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return
	}

	resp, err := client.Do(req)
	if err != nil {
		return
	}

	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		// A minimal runtime agent does not implement the full-node
		// /api/node endpoint. If the agent API answers, treat the node as a
		// runtime node and remember that so existing full-kind records created
		// before the kind selector existed recover on their own.
		if resp.StatusCode == http.StatusNotFound && node.ID != 0 {
			originalKind := node.Kind
			node.Kind = model.NodeKindRuntime
			runtimeNode, runtimeErr := initRuntimeNode(ctx, node)
			if runtimeErr == nil {
				if db := model.UseDB(); db != nil {
					if updateErr := db.Model(&model.Node{}).Where("id = ?", node.ID).Update("kind", model.NodeKindRuntime).Error; updateErr != nil {
						logger.Warnf("Persist auto-detected runtime node kind failed: node=%d error=%v", node.ID, updateErr)
					}
				}
				return runtimeNode, nil
			}
			node.Kind = originalKind
		}
		return n, cosy.WrapErrorWithParams(ErrNodeAnalyticsFailed, resp.Status)
	}

	err = json.NewDecoder(resp.Body).Decode(&n.NodeInfo)
	if err != nil {
		return
	}

	return
}

// initRuntimeNode probes a minimal agent through its versioned API instead of
// the full-node /api/node endpoint.
func initRuntimeNode(ctx context.Context, node *model.Node) (*Node, error) {
	client, err := agentclient.New(node)
	if err != nil {
		return nil, err
	}
	info, err := client.Info(ctx)
	if err != nil {
		return nil, err
	}
	status, err := client.Status(ctx)
	if err != nil {
		return nil, err
	}
	return &Node{
		Node: node,
		NodeInfo: NodeInfo{
			NodeRuntimeInfo: version.RuntimeInfo{
				OS:         info.GOOS,
				Arch:       info.GOARCH,
				ExPath:     info.Nginx.SbinPath,
				CurVersion: &version.Info{Version: info.AgentVersion},
			},
			Version:        info.AgentVersion,
			CPUNum:         status.System.CPUNum,
			MemoryTotal:    status.System.MemoryTotal,
			DiskTotal:      status.System.DiskTotal,
			Kind:           model.NodeKindRuntime,
			AgentVersion:   info.AgentVersion,
			RuntimeVersion: info.RuntimeVersion,
			Capabilities:   info.Capabilities,
		},
		NodeStat: NodeStat{
			AvgLoad:       &load.AvgStat{Load1: status.System.Load1, Load5: status.System.Load5, Load15: status.System.Load15},
			CPUPercent:    status.System.CPUPercent,
			MemoryPercent: status.System.MemoryPercent,
			DiskPercent:   status.System.DiskPercent,
			Network:       net.IOCountersStat{},
			Status:        true,
			ResponseAt:    time.Now(),
		},
	}, nil
}
