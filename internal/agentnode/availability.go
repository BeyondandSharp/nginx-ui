package agentnode

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/upstream"
	"github.com/0xJacky/Nginx-UI/internal/upstream/probe"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"golang.org/x/sync/singleflight"
)

// AvailabilityPushInterval is how often a WebSocket subscriber gets a fresh
// availability snapshot. It matches the original node-side push cadence, so
// the frontend needs no change.
const AvailabilityPushInterval = 5 * time.Second

// availabilityCacheTTL keeps an HTTP read and a WebSocket push that land in
// the same tick from probing the node twice. It is a variable so tests can
// force a refresh.
var availabilityCacheTTL = 3 * time.Second

// AvailabilitySnapshot is the availability of one agent node, measured from
// the node itself. It is immutable once published, so the HTTP and WebSocket
// handlers can read it concurrently.
type AvailabilitySnapshot struct {
	Results        map[string]*upstream.Status
	Targets        []*upstream.TargetInfo
	LastUpdateTime time.Time
	TargetCount    int
}

// SocketStatus is one row of the upstream socket list, matching the shape the
// original handler in api/upstream returns.
type SocketStatus struct {
	Socket       string           `json:"socket"`
	Host         string           `json:"host"`
	Port         string           `json:"port"`
	Type         string           `json:"type"`
	IsConsul     bool             `json:"is_consul"`
	UpstreamName string           `json:"upstream_name"`
	LastCheck    string           `json:"last_check"`
	Status       *upstream.Status `json:"status"`
	Enabled      bool             `json:"enabled"`
}

// cachedAvailability is one agent's last availability snapshot.
type cachedAvailability struct {
	snapshot  *AvailabilitySnapshot
	fetchedAt time.Time
}

var availabilityState = struct {
	sync.Mutex
	entries map[uint64]cachedAvailability
}{entries: make(map[uint64]cachedAvailability)}

var availabilityGroup singleflight.Group

// AvailabilityFor returns the availability of an agent node, probing it when
// the cached answer is older than the cache lifetime. Concurrent callers for
// the same node share one probe, so several open pages do not multiply the
// load on the node.
func AvailabilityFor(ctx context.Context, node *model.Node) (*AvailabilitySnapshot, error) {
	if node == nil || node.ID == 0 {
		return nil, &Error{Status: 502, Message: "the agent node is not available"}
	}
	if snapshot, ok := freshAvailability(node.ID); ok {
		return snapshot, nil
	}

	value, err, _ := availabilityGroup.Do(strconv.FormatUint(node.ID, 10), func() (any, error) {
		if snapshot, ok := freshAvailability(node.ID); ok {
			return snapshot, nil
		}
		cfg, err := ReadAgentConfig(ctx, node)
		if err != nil {
			return nil, err
		}
		snapshot, err := probeAvailability(ctx, node, cfg)
		if err != nil {
			return nil, err
		}
		availabilityState.Lock()
		availabilityState.entries[node.ID] = cachedAvailability{snapshot: snapshot, fetchedAt: time.Now()}
		availabilityState.Unlock()
		return snapshot, nil
	})
	if err != nil {
		return nil, err
	}
	snapshot, ok := value.(*AvailabilitySnapshot)
	if !ok {
		return nil, &Error{Status: 502, Message: "the availability of the agent node is unavailable"}
	}
	return snapshot, nil
}

// CachedAvailability returns the last availability snapshot of a node without
// probing it, so the socket list can render the health it already has.
func CachedAvailability(nodeID uint64) (*AvailabilitySnapshot, bool) {
	availabilityState.Lock()
	entry, ok := availabilityState.entries[nodeID]
	availabilityState.Unlock()
	if !ok {
		return nil, false
	}
	return entry.snapshot, true
}

// freshAvailability returns the cached snapshot while it is still young enough
// to serve without a new probe.
func freshAvailability(nodeID uint64) (*AvailabilitySnapshot, bool) {
	availabilityState.Lock()
	entry, ok := availabilityState.entries[nodeID]
	availabilityState.Unlock()
	if !ok || time.Since(entry.fetchedAt) >= availabilityCacheTTL {
		return nil, false
	}
	return entry.snapshot, true
}

// ResetAvailabilityCache drops every cached snapshot. It exists for tests that
// share a process.
func ResetAvailabilityCache() {
	availabilityState.Lock()
	availabilityState.entries = make(map[uint64]cachedAvailability)
	availabilityState.Unlock()
	availabilityGroup = singleflight.Group{}
}

// probeAvailability collects the targets of the node configuration and asks
// the node to probe them. Disabled sockets are collected for the list but not
// probed, and targets a node cannot probe (dynamic service discovery) are left
// out of the results.
func probeAvailability(ctx context.Context, node *model.Node, cfg *AgentConfig) (*AvailabilitySnapshot, error) {
	targets, _ := collectAgentTargets(cfg)

	sockets := make([]string, 0, len(targets))
	for _, target := range targets {
		if target.ProxyTarget.IsConsul {
			continue
		}
		socket := targetSocket(target.ProxyTarget)
		if socket == "" {
			continue
		}
		enabled, err := SocketEnabled(ctx, node.ID, socket)
		if err != nil {
			return nil, err
		}
		if enabled {
			sockets = append(sockets, socket)
		}
	}

	results := make(map[string]*upstream.Status, len(sockets))
	if len(sockets) > 0 {
		probed, err := ClientFor(node).Probe(ctx, sockets)
		if err != nil {
			return nil, err
		}
		for _, socket := range sockets {
			status := &upstream.Status{}
			if result, ok := probed[socket]; ok {
				status.Online = result.Online
				status.Latency = float32(result.Latency)
			}
			results[socket] = status
		}
	}

	now := time.Now()
	for _, target := range targets {
		target.LastSeen = now
	}
	return &AvailabilitySnapshot{
		Results:        results,
		Targets:        targets,
		LastUpdateTime: now,
		TargetCount:    len(targets),
	}, nil
}

// SocketListFor returns every upstream socket of an agent node with its
// enabled switch and the last probe result, plus the controller-wide health
// check setting the page displays.
func SocketListFor(ctx context.Context, node *model.Node) ([]SocketStatus, bool, error) {
	cfg, err := ReadAgentConfig(ctx, node)
	if err != nil {
		return nil, false, err
	}
	targets, names := collectAgentTargets(cfg)
	snapshot, _ := CachedAvailability(node.ID)

	result := make([]SocketStatus, 0, len(targets))
	for _, target := range targets {
		socket := targetSocket(target.ProxyTarget)
		if socket == "" {
			continue
		}
		enabled, err := SocketEnabled(ctx, node.ID, socket)
		if err != nil {
			return nil, false, err
		}
		info := SocketStatus{
			Socket:       socket,
			Host:         target.Host,
			Port:         target.Port,
			Type:         target.Type,
			IsConsul:     target.IsConsul,
			UpstreamName: names[socket],
			Enabled:      enabled,
		}
		if snapshot != nil {
			info.Status = snapshot.Results[socket]
			info.LastCheck = snapshot.LastUpdateTime.Format("2006-01-02 15:04:05")
		}
		result = append(result, info)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Socket < result[j].Socket })

	globalHealthCheckEnabled, _ := UpstreamHealthCheck()
	return result, globalHealthCheckEnabled, nil
}

// UpstreamHealthCheck reports the controller-wide upstream check setting. An
// agent has no node-side setting to read, so the controller's global switch is
// the same fact for every node it manages while it probes on demand.
func UpstreamHealthCheck() (enabled bool, intervalSeconds int) {
	return settings.UpstreamCheckSettings.Enabled, settings.UpstreamCheckSettings.IntervalSeconds
}

// collectAgentTargets parses every configuration file of the node into unique
// probe targets and the upstream each target belongs to. Targets are sorted by
// socket so the API answer and the tests see a stable order.
//
// A proxy_pass can name an upstream group defined in another file, and parsing
// one file cannot know that, so the upstream names are collected first: a pass
// directive whose host is a known group is a reference, not a target. This is
// the filter the node-side scanner applies to the whole configuration.
func collectAgentTargets(cfg *AgentConfig) ([]*upstream.TargetInfo, map[string]string) {
	parsed := make([]*upstream.ParseResult, len(cfg.Files))
	knownUpstreams := make(map[string]bool)
	for i := range cfg.Files {
		result := upstream.ParseProxyTargetsAndUpstreamsFromRawContent(cfg.Files[i].Content)
		parsed[i] = result
		for name := range result.Upstreams {
			knownUpstreams[name] = true
		}
	}

	targets := make([]*upstream.TargetInfo, 0)
	names := make(map[string]string)
	seen := make(map[string]bool)
	now := time.Now()

	for i := range cfg.Files {
		file := &cfg.Files[i]
		result := parsed[i]
		for _, target := range result.ProxyTargets {
			if target.Type != "upstream" && knownUpstreams[target.Host] {
				continue
			}
			socket := targetSocket(target)
			if socket == "" || seen[socket] {
				continue
			}
			seen[socket] = true
			targets = append(targets, &upstream.TargetInfo{
				ProxyTarget: target,
				ConfigPath:  file.Path,
				LastSeen:    now,
			})
		}
		for name, servers := range result.Upstreams {
			for _, target := range servers {
				socket := targetSocket(target)
				if socket == "" {
					continue
				}
				if _, ok := names[socket]; !ok {
					names[socket] = name
				}
			}
		}
	}

	sort.Slice(targets, func(i, j int) bool {
		return targetSocket(targets[i].ProxyTarget) < targetSocket(targets[j].ProxyTarget)
	})
	return targets, names
}

// targetSocket returns the availability key of a proxy target, or "" when the
// target cannot be probed.
func targetSocket(target upstream.ProxyTarget) string {
	if target.Host == "" || target.Port == "" {
		return ""
	}
	return probe.Address(target.Host, target.Port)
}
