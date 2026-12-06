package agentnode

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"
)

const (
	// infoRequestTimeout bounds the classification request made by the
	// controller itself. It is deliberately short: the node proxy must not
	// hold a browser request for long before falling back to proxying.
	infoRequestTimeout = 10 * time.Second
	// maxInfoBody caps the response of GET /api/agent/info.
	maxInfoBody = 1 << 20
)

// Cache lifetimes. They are variables so tests can shorten them without
// sleeping for minutes.
var (
	infoSuccessTTL = 5 * time.Minute
	infoFailureTTL = 30 * time.Second
)

// LogDefaults carries the log paths an agent resolves relative access_log and
// error_log directives against.
type LogDefaults struct {
	Access string `json:"access"`
	Error  string `json:"error"`
	Prefix string `json:"prefix"`
}

// Info is the controller-side view of GET /api/agent/info. AgentMode reports
// whether the node runs an agent, AgentProtocol its wire protocol, and
// Capabilities the primitives the agent serves. A full Nginx UI node answers
// capabilities=null, which is represented as a nil slice.
type Info struct {
	AgentMode     bool        `json:"agent_mode"`
	AgentProtocol int         `json:"agent_protocol"`
	Capabilities  []string    `json:"capabilities"`
	ConfDir       string      `json:"conf_dir"`
	LogDefaults   LogDefaults `json:"log_defaults"`
}

// cachedInfo is one cache entry. A failed lookup is cached too, with a shorter
// TTL, so an unreachable node does not cost every proxied request a timeout.
// fingerprint invalidates the entry as soon as a field that affects how the
// node is reached or classified changes (URL, credential or enabled flag).
type cachedInfo struct {
	info        *Info
	err         error
	fetchedAt   time.Time
	fingerprint string
}

var infoCache = struct {
	sync.Mutex
	entries map[uint64]cachedInfo
}{entries: make(map[uint64]cachedInfo)}

var infoGroup singleflight.Group

// InfoFor returns the cached agent information of node, fetching it with the
// controller's stored node credential when the cache is empty. Concurrent calls
// for the same node share one request.
func InfoFor(c *gin.Context, node *model.Node) (*Info, error) {
	if node == nil || node.ID == 0 {
		return nil, errors.New("agent node is not available")
	}
	if entry, ok := freshInfo(node); ok {
		return entry.info, entry.err
	}

	// The classification must survive a client that disconnects while the
	// request is being answered; otherwise a canceled browser request would
	// cache a failure for the whole node.
	var ctx context.Context
	if c != nil && c.Request != nil {
		ctx = context.WithoutCancel(c.Request.Context())
	} else {
		ctx = context.Background()
	}

	result, _, _ := infoGroup.Do(strconv.FormatUint(node.ID, 10), func() (any, error) {
		if entry, ok := freshInfo(node); ok {
			return entry, nil
		}
		info, err := fetchInfo(ctx, node)
		entry := cachedInfo{
			info:        info,
			err:         err,
			fetchedAt:   time.Now(),
			fingerprint: nodeFingerprint(node),
		}
		infoCache.Lock()
		infoCache.entries[node.ID] = entry
		infoCache.Unlock()
		return entry, nil
	})
	entry, ok := result.(cachedInfo)
	if !ok {
		return nil, errors.New("agent node information is unavailable")
	}
	return entry.info, entry.err
}

// RememberInfo stores information the caller fetched itself. The controller's
// agent-info endpoint calls it after a successful GET /api/agent/info, so
// switching to a node in the UI does not cost a second classification request.
func RememberInfo(node *model.Node, info *Info) {
	if node == nil || node.ID == 0 || info == nil {
		return
	}
	stored := *info
	stored.Capabilities = append([]string(nil), info.Capabilities...)
	infoCache.Lock()
	infoCache.entries[node.ID] = cachedInfo{
		info:        &stored,
		fetchedAt:   time.Now(),
		fingerprint: nodeFingerprint(node),
	}
	infoCache.Unlock()
}

// CachedInfo returns the agent information already cached for nodeID without
// making a network request and without triggering a singleflight lookup. It
// reports false when the node has not been classified yet or when the entry
// expired, so a caller that cannot wait (such as the node list answered before
// the analytic poller reached the node) can fall back to its own data.
func CachedInfo(nodeID uint64) (*Info, bool) {
	if nodeID == 0 {
		return nil, false
	}
	infoCache.Lock()
	entry, ok := infoCache.entries[nodeID]
	infoCache.Unlock()
	if !ok || entry.err != nil || entry.info == nil {
		return nil, false
	}
	if time.Since(entry.fetchedAt) >= infoSuccessTTL {
		return nil, false
	}
	info := *entry.info
	info.Capabilities = append([]string(nil), entry.info.Capabilities...)
	return &info, true
}

// ResetInfoCache drops every cached classification. It exists for tests that
// share a process and a database.
func ResetInfoCache() {
	infoCache.Lock()
	infoCache.entries = make(map[uint64]cachedInfo)
	infoCache.Unlock()
	infoGroup = singleflight.Group{}
}

// freshInfo returns the cached entry when it is still valid for node.
func freshInfo(node *model.Node) (cachedInfo, bool) {
	infoCache.Lock()
	entry, ok := infoCache.entries[node.ID]
	infoCache.Unlock()
	if !ok {
		return cachedInfo{}, false
	}
	if entry.fingerprint != nodeFingerprint(node) {
		return cachedInfo{}, false
	}
	ttl := infoSuccessTTL
	if entry.err != nil {
		ttl = infoFailureTTL
	}
	if time.Since(entry.fetchedAt) >= ttl {
		return cachedInfo{}, false
	}
	return entry, true
}

// nodeFingerprint identifies the node fields that can change how the node is
// reached or classified. It is a digest, not the values, so the cache never
// holds another copy of the credential.
//
// Node.UpdatedAt is deliberately not the invalidation key: the node transport
// updates nodes.last_credential_use_at after every signed request and GORM
// bumps updated_at with it, which would invalidate the cache on every request
// the controller itself makes.
func nodeFingerprint(node *model.Node) string {
	hash := sha256.New()
	var length [8]byte
	write := func(value string) {
		binary.BigEndian.PutUint64(length[:], uint64(len(value)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write([]byte(value))
	}
	write(node.URL)
	write(strconv.FormatBool(node.Enabled))
	write(node.AuthMethod)
	write(node.CredentialStatus)
	write(node.Token)
	write(string(node.EncryptedLegacySecret))
	return hex.EncodeToString(hash.Sum(nil))
}

// fetchInfo queries the node with the credential the controller stores for it.
// Error messages deliberately omit the response body and the credential: the
// body can echo node internals and the credential must never reach a log or a
// browser.
func fetchInfo(ctx context.Context, node *model.Node) (*Info, error) {
	client, err := nodeauth.NewHTTPClient(node, infoRequestTimeout)
	if err != nil {
		return nil, fmt.Errorf("failed to prepare the request to node %d", node.ID)
	}
	target, err := node.GetUrl("/api/agent/info")
	if err != nil {
		return nil, fmt.Errorf("node %d has an invalid URL", node.ID)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to build the request to node %d", node.ID)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("failed to query node %d", node.ID)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return nil, fmt.Errorf("node %d returned HTTP %d", node.ID, response.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, maxInfoBody))
	if err != nil {
		return nil, fmt.Errorf("failed to read the response from node %d", node.ID)
	}
	var info Info
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("node %d returned invalid agent information", node.ID)
	}
	return &info, nil
}
