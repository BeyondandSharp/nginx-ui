package agentnode

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentupgrade"
	"github.com/0xJacky/Nginx-UI/model"
	"golang.org/x/sync/singleflight"
)

const (
	// nodeOSWindows is the operating system value a Windows agent reports in
	// node_runtime_info.os.
	nodeOSWindows = "windows"
)

// Cache lifetimes of the reported node operating system. They are variables so
// tests can shorten them without sleeping for minutes.
var (
	// nodeOSSuccessTTL bounds how long a reported operating system is reused.
	nodeOSSuccessTTL = 10 * time.Minute
	// nodeOSFailureTTL bounds how long a failed lookup is remembered so an
	// unreachable node does not add a timeout to every site operation.
	nodeOSFailureTTL = 30 * time.Second
	// nodeOSLookupTimeout bounds one GET /api/node made for the OS lookup.
	nodeOSLookupTimeout = 10 * time.Second
)

// cachedNodeOS is one operating system cache entry. A failed lookup is cached
// too, with a shorter TTL, so an unreachable node does not cost every site
// operation a timeout. The fingerprint invalidates the entry as soon as a
// field that affects how the node is reached changes.
type cachedNodeOS struct {
	goos        string
	err         error
	fetchedAt   time.Time
	fingerprint string
}

var nodeOSCache = struct {
	sync.Mutex
	entries map[uint64]cachedNodeOS
}{entries: make(map[uint64]cachedNodeOS)}

var nodeOSGroup singleflight.Group

// nodeOperatingSystem returns the operating system the node's agent reported,
// or "" when it cannot be determined: a legacy protocol-1 agent, a missing
// field, or an unreachable node. The result is cached per node so a batch of
// operations makes at most one GET /api/node request. Callers must treat ""
// as the non-Windows default and never fail an operation because of it.
func nodeOperatingSystem(ctx context.Context, node *model.Node) string {
	if node == nil || node.ID == 0 {
		return ""
	}
	if entry, ok := freshNodeOS(node); ok {
		return entry.goos
	}
	if ctx == nil {
		ctx = context.Background()
	}

	// A canceled browser request must not cache a failure for the whole node;
	// the lookup is shared and bounded by its own timeout.
	baseCtx := context.WithoutCancel(ctx)
	result, _, _ := nodeOSGroup.Do(strconv.FormatUint(node.ID, 10), func() (any, error) {
		if entry, ok := freshNodeOS(node); ok {
			return entry, nil
		}
		requestCtx, cancel := context.WithTimeout(baseCtx, nodeOSLookupTimeout)
		defer cancel()
		goos, err := fetchNodeOS(requestCtx, node)
		entry := cachedNodeOS{
			goos:        goos,
			err:         err,
			fetchedAt:   time.Now(),
			fingerprint: nodeFingerprint(node),
		}
		nodeOSCache.Lock()
		nodeOSCache.entries[node.ID] = entry
		nodeOSCache.Unlock()
		return entry, nil
	})
	entry, ok := result.(cachedNodeOS)
	if !ok || entry.fingerprint != nodeFingerprint(node) {
		return ""
	}
	return entry.goos
}

// fetchNodeOS reads node_runtime_info.os from GET /api/node through the signed
// node client of the upgrade package, which already knows that endpoint.
func fetchNodeOS(ctx context.Context, node *model.Node) (string, error) {
	info, err := agentupgrade.ClientFor(node).NodeInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.RuntimeOS(), nil
}

// freshNodeOS returns the cached entry when it is still valid for node.
func freshNodeOS(node *model.Node) (cachedNodeOS, bool) {
	nodeOSCache.Lock()
	entry, ok := nodeOSCache.entries[node.ID]
	nodeOSCache.Unlock()
	if !ok {
		return cachedNodeOS{}, false
	}
	if entry.fingerprint != nodeFingerprint(node) {
		return cachedNodeOS{}, false
	}
	ttl := nodeOSSuccessTTL
	if entry.err != nil {
		ttl = nodeOSFailureTTL
	}
	if time.Since(entry.fetchedAt) >= ttl {
		return cachedNodeOS{}, false
	}
	return entry, true
}

// ResetNodeOSCache drops every cached operating system. It exists for tests
// that share a process and a database.
func ResetNodeOSCache() {
	nodeOSCache.Lock()
	nodeOSCache.entries = make(map[uint64]cachedNodeOS)
	nodeOSCache.Unlock()
	nodeOSGroup = singleflight.Group{}
}
