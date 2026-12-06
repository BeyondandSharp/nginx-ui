// Package agent exposes the information a controller needs before it
// manages an agent node: whether the target runs in agent mode, which
// protocol it speaks, its version and the control APIs it serves.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	// agentInfoTimeout bounds the outbound request made while reading a
	// remote agent's information.
	agentInfoTimeout = 10 * time.Second
	// maxAgentInfoBody caps the response relayed from an agent.
	maxAgentInfoBody = 1 << 20
)

// Info is the agent information response. Capabilities is null on a
// controller, which does not serve the agent control APIs.
type Info struct {
	AgentMode     bool     `json:"agent_mode"`
	AgentProtocol int      `json:"agent_protocol"`
	Version       string   `json:"version"`
	Capabilities  []string `json:"capabilities"`
	// ConfDir and LogDefaults are only reported by a standalone agent. They
	// let the controller turn the node's absolute paths into relative ones.
	ConfDir     string                 `json:"conf_dir,omitempty"`
	LogDefaults *agentnode.LogDefaults `json:"log_defaults,omitempty"`
}

// InitRouter registers the agent information endpoint. The agent mounts it
// behind node authentication; the controller mounts it on its local routes
// so a selected remote node is queried directly instead of being forwarded.
func InitRouter(r *gin.RouterGroup) {
	r.GET("agent/info", GetInfo)
	r.GET("agent/cert_sync/status", GetCertSyncStatus)
	r.POST("agent/cert_sync/resync", PostCertSyncResync)
}

// GetInfo answers with this process's agent information. On a controller,
// ?node_id=N makes it relay the information of that node instead.
func GetInfo(c *gin.Context) {
	// An agent only ever describes itself: node_id has no meaning there.
	if agentmode.Enabled() {
		c.JSON(http.StatusOK, localInfo(true))
		return
	}

	nodeID, err := parseNodeID(c.Query("node_id"))
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if nodeID == 0 {
		c.JSON(http.StatusOK, localInfo(false))
		return
	}

	info, node, err := remoteInfo(c, nodeID)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}

	// Cache the classification with the controller's own view of the node so
	// the node proxy does not repeat this request, and map the primitive
	// capabilities to the UI capabilities the controller actually serves. A
	// legacy agent (protocol 1) keeps relaying its own capabilities unchanged.
	agentInfo := &agentnode.Info{
		AgentMode:     info.AgentMode,
		AgentProtocol: info.AgentProtocol,
		Capabilities:  info.Capabilities,
		ConfDir:       info.ConfDir,
	}
	if info.LogDefaults != nil {
		agentInfo.LogDefaults = *info.LogDefaults
	}
	agentnode.RememberInfo(node, agentInfo)
	if agentnode.IsStandaloneAgent(agentInfo) {
		info.Capabilities = agentnode.UICapabilities(agentInfo)
	}
	c.JSON(http.StatusOK, info)
}

func localInfo(isAgent bool) Info {
	info := Info{
		AgentMode:     isAgent,
		AgentProtocol: agentmode.Protocol,
		Version:       version.GetVersionInfo().Version,
	}
	if isAgent {
		info.Capabilities = agentmode.Capabilities()
	}
	return info
}

func parseNodeID(raw string) (uint64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	nodeID, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, errors.New("node_id must be a non-negative integer")
	}
	return nodeID, nil
}

// remoteInfo fetches the agent information of a node using the credential
// this controller stores for it. Errors deliberately omit the response body
// and the credential: the body can echo node internals and the credential
// must never reach a log.
func remoteInfo(c *gin.Context, nodeID uint64) (Info, *model.Node, error) {
	node, err := query.Node.Where(query.Node.ID.Eq(nodeID)).First()
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Info{}, nil, fmt.Errorf("node %d not found", nodeID)
		}
		return Info{}, nil, fmt.Errorf("failed to load node %d", nodeID)
	}

	client, err := nodeauth.NewHTTPClient(node, agentInfoTimeout)
	if err != nil {
		return Info{}, nil, fmt.Errorf("failed to prepare the request to node %d", nodeID)
	}
	target, err := node.GetUrl("/api/agent/info")
	if err != nil {
		return Info{}, nil, fmt.Errorf("node %d has an invalid URL", nodeID)
	}

	request, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, target, nil)
	if err != nil {
		return Info{}, nil, fmt.Errorf("failed to build the request to node %d", nodeID)
	}
	response, err := client.Do(request)
	if err != nil {
		return Info{}, nil, fmt.Errorf("failed to query node %d", nodeID)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return Info{}, nil, fmt.Errorf("node %d returned HTTP %d", nodeID, response.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxAgentInfoBody))
	if err != nil {
		return Info{}, nil, fmt.Errorf("failed to read the response from node %d", nodeID)
	}
	var info Info
	if err := json.Unmarshal(body, &info); err != nil {
		return Info{}, nil, fmt.Errorf("node %d returned invalid agent information", nodeID)
	}
	return info, node, nil
}
