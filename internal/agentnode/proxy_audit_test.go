package agentnode_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	auditapi "github.com/0xJacky/Nginx-UI/api/audit"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy/logger"
)

// TestDispatchedRequestAuditCarriesNodeID drives a request through the real
// audit middleware and the real node proxy. A request the controller answered
// for a selected node must be attributed to that node, not to the controller.
func TestDispatchedRequestAuditCarriesNodeID(t *testing.T) {
	fixture := setupProxyDispatchFixture(t)
	node := fixture.newNode(t, "agent", true)

	var mu sync.Mutex
	var entries []map[string]string
	previous := logger.GetMonitorReporter()
	logger.SetMonitorReporter(func(_ string, logMap map[string]string) {
		entry := make(map[string]string, len(logMap))
		for key, value := range logMap {
			entry[key] = value
		}
		mu.Lock()
		entries = append(entries, entry)
		mu.Unlock()
	})
	t.Cleanup(func() { logger.SetMonitorReporter(previous) })

	var dispatched atomic.Bool
	router := gin.New()
	router.Use(auditapi.LoggingMiddleware())
	group := router.Group("/api", middleware.AuthRequired(), middleware.Proxy())
	group.GET("/dispatch-audit", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"handler": "original"})
	})
	agentnode.Register(http.MethodGet, "/api/dispatch-audit", "sites", func(c *gin.Context) {
		dispatched.Store(true)
		c.JSON(http.StatusOK, gin.H{"handler": "agentnode"})
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	status, body := sendNodeRequest(t, server, "/api/dispatch-audit", node.ID)
	require.Equal(t, http.StatusOK, status, body)
	require.True(t, dispatched.Load())

	deadline := time.Now().Add(30 * time.Second)
	var entry map[string]string
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(entries) > 0 {
			entry = entries[0]
		}
		mu.Unlock()
		if entry != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.NotNil(t, entry, "the dispatched request was not audited")
	assert.Equal(t, strconv.FormatUint(node.ID, 10), entry["node_id"])
}
