package agentnode

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const standaloneInfoJSON = `{
	"agent_mode": true,
	"agent_protocol": 2,
	"version": "test",
	"capabilities": ["analytic","nginx","config","files","sites","probe","cert_sync","self_check","logs","upgrade"],
	"conf_dir": "/srv/nginx",
	"log_defaults": {"access": "/var/log/nginx/access.log", "error": "/var/log/nginx/error.log", "prefix": "/srv/nginx"}
}`

// newInfoServer starts a fake agent that answers /api/agent/info with payload
// and counts the requests it receives.
func newInfoServer(t *testing.T, payload string, status int, delay time.Duration) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/info" {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		if delay > 0 {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(payload))
		}
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func TestInfoForCachesSuccess(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, requests := newInfoServer(t, standaloneInfoJSON, http.StatusOK, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)

	c := newTestContext(t)
	info, err := InfoFor(c, node)
	require.NoError(t, err)
	assert.True(t, info.AgentMode)
	assert.Equal(t, 2, info.AgentProtocol)
	assert.Equal(t, "/srv/nginx", info.ConfDir)
	assert.Equal(t, "/var/log/nginx/error.log", info.LogDefaults.Error)
	assert.True(t, IsStandaloneAgent(info))

	// The second call is served from the cache.
	infoAgain, err := InfoFor(newTestContext(t), node)
	require.NoError(t, err)
	assert.Equal(t, info.Capabilities, infoAgain.Capabilities)
	assert.EqualValues(t, 1, requests.Load())

	// A change to the node URL or credential invalidates the entry immediately.
	require.NoError(t, database.Model(&model.Node{}).Where("id = ?", node.ID).
		Update("url", server.URL+"/").Error)
	_, err = InfoFor(newTestContext(t), reloadNode(t, database, node))
	require.NoError(t, err)
	assert.EqualValues(t, 2, requests.Load())
}

// TestInfoForIgnoresCredentialUseTimestamp keeps the cache useful: the node
// transport updates last_credential_use_at after every signed request, and GORM
// bumps updated_at with it. That must not invalidate the classification.
func TestInfoForIgnoresCredentialUseTimestamp(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, requests := newInfoServer(t, standaloneInfoJSON, http.StatusOK, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)

	_, err := InfoFor(newTestContext(t), node)
	require.NoError(t, err)
	require.EqualValues(t, 1, requests.Load())

	require.NoError(t, database.Model(&model.Node{}).Where("id = ?", node.ID).
		Update("last_credential_use_at", time.Now()).Error)
	_, err = InfoFor(newTestContext(t), reloadNode(t, database, node))
	require.NoError(t, err)
	assert.EqualValues(t, 1, requests.Load(), "a credential-use timestamp must not invalidate the cache")
}

func TestInfoForCachesFailure(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, requests := newInfoServer(t, "", http.StatusInternalServerError, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)

	_, err := InfoFor(newTestContext(t), node)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "agentnode-test-node-secret")
	assert.NotContains(t, err.Error(), "agent-test-node-secret")

	// A failure is cached briefly so a proxied request does not wait for the
	// timeout every time.
	_, err = InfoFor(newTestContext(t), node)
	require.Error(t, err)
	assert.EqualValues(t, 1, requests.Load())

	// Once the failure TTL expires the node is queried again.
	originalTTL := infoFailureTTL
	infoFailureTTL = 0
	t.Cleanup(func() { infoFailureTTL = originalTTL })
	_, err = InfoFor(newTestContext(t), node)
	require.Error(t, err)
	assert.EqualValues(t, 2, requests.Load())
}

func TestInfoForSharesConcurrentRequests(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)

	var requests atomic.Int64
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(standaloneInfoJSON))
	}))
	t.Cleanup(server.Close)

	node := newTestAgentNode(t, database, "agent", server.URL)

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := InfoFor(newTestContext(t), node)
			errs <- err
		}()
	}

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent was never queried")
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.EqualValues(t, 1, requests.Load())
}

func TestRememberInfoFeedsCache(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, requests := newInfoServer(t, standaloneInfoJSON, http.StatusOK, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)
	server.Close()

	stored := &Info{
		AgentMode:     true,
		AgentProtocol: 2,
		Capabilities:  []string{"nginx", "sites", "files"},
		ConfDir:       "/srv/nginx",
	}
	RememberInfo(node, stored)

	info, err := InfoFor(newTestContext(t), node)
	require.NoError(t, err)
	assert.Equal(t, stored.Capabilities, info.Capabilities)
	assert.Equal(t, "/srv/nginx", info.ConfDir)
	assert.Zero(t, requests.Load(), "RememberInfo must make InfoFor avoid the network")
}

func TestInfoForRejectsMissingNode(t *testing.T) {
	withTestSettings(t)
	gin.SetMode(gin.TestMode)
	_, err := InfoFor(newTestContext(t), nil)
	require.Error(t, err)
}

func TestInfoForInvalidPayload(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, _ := newInfoServer(t, `{"agent_mode":`, http.StatusOK, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)

	_, err := InfoFor(newTestContext(t), node)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "invalid agent information"))
}

func TestCachedInfoNeverTriggersNetwork(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, requests := newInfoServer(t, standaloneInfoJSON, http.StatusOK, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)

	_, ok := CachedInfo(node.ID)
	assert.False(t, ok, "nothing is cached before the first classification")
	assert.Zero(t, requests.Load())

	RememberInfo(node, &Info{AgentMode: true, AgentProtocol: 2, Capabilities: []string{"sites"}})
	cached, ok := CachedInfo(node.ID)
	require.True(t, ok)
	assert.True(t, cached.AgentMode)
	assert.Equal(t, 2, cached.AgentProtocol)
	assert.Equal(t, []string{"sites"}, cached.Capabilities)
	assert.Zero(t, requests.Load())

	// The returned value is a copy: mutating it must not corrupt the cache.
	cached.Capabilities[0] = "mutated"
	cachedAgain, ok := CachedInfo(node.ID)
	require.True(t, ok)
	assert.Equal(t, []string{"sites"}, cachedAgain.Capabilities)

	// An expired entry is not returned.
	originalTTL := infoSuccessTTL
	infoSuccessTTL = 0
	t.Cleanup(func() { infoSuccessTTL = originalTTL })
	_, ok = CachedInfo(node.ID)
	assert.False(t, ok)
}

func TestCachedInfoSkipsFailures(t *testing.T) {
	withTestSettings(t)
	database := newTestDB(t)
	server, _ := newInfoServer(t, "", http.StatusInternalServerError, 0)
	node := newTestAgentNode(t, database, "agent", server.URL)

	_, err := InfoFor(newTestContext(t), node)
	require.Error(t, err)
	_, ok := CachedInfo(node.ID)
	assert.False(t, ok)
	_, ok = CachedInfo(0)
	assert.False(t, ok)
}

func TestInfoJSONRoundTrip(t *testing.T) {
	var info Info
	require.NoError(t, json.Unmarshal([]byte(standaloneInfoJSON), &info))
	assert.Equal(t, LogDefaults{
		Access: "/var/log/nginx/access.log",
		Error:  "/var/log/nginx/error.log",
		Prefix: "/srv/nginx",
	}, info.LogDefaults)
}
