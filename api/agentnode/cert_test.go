package agentnode

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newCertPayloadContext(t *testing.T, body string, nodeID uint64) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/api/certs", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if nodeID != 0 {
		c.Set(agentnode.NodeContextKey, &model.Node{Model: model.Model{ID: nodeID}, Name: "router"})
	}
	return c
}

func readSyncNodeIDs(t *testing.T, c *gin.Context) []uint64 {
	t.Helper()
	body, err := io.ReadAll(c.Request.Body)
	require.NoError(t, err)
	var payload struct {
		SyncNodeIDs []uint64 `json:"sync_node_ids"`
		Name        string   `json:"name"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	return payload.SyncNodeIDs
}

func TestInjectSelectedSyncNode(t *testing.T) {
	t.Run("missing target defaults to the selected node", func(t *testing.T) {
		c := newCertPayloadContext(t, `{"name":"example.com","ssl_certificate_path":"/srv/nginx/ssl/fullchain.cer"}`, 5)
		injectSelectedSyncNode(c)
		assert.Equal(t, []uint64{5}, readSyncNodeIDs(t, c))
	})

	t.Run("empty target defaults to the selected node", func(t *testing.T) {
		c := newCertPayloadContext(t, `{"name":"example.com","sync_node_ids":[]}`, 5)
		injectSelectedSyncNode(c)
		assert.Equal(t, []uint64{5}, readSyncNodeIDs(t, c))
	})

	t.Run("an explicit target is kept", func(t *testing.T) {
		c := newCertPayloadContext(t, `{"name":"example.com","sync_node_ids":[3]}`, 5)
		injectSelectedSyncNode(c)
		assert.Equal(t, []uint64{3}, readSyncNodeIDs(t, c))
	})

	t.Run("the local instance is left alone", func(t *testing.T) {
		body := `{"name":"example.com"}`
		c := newCertPayloadContext(t, body, 0)
		injectSelectedSyncNode(c)
		read, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		assert.Equal(t, body, string(read))
	})

	t.Run("a body that is not a JSON object is passed through", func(t *testing.T) {
		body := `not json`
		c := newCertPayloadContext(t, body, 5)
		injectSelectedSyncNode(c)
		read, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		assert.Equal(t, body, string(read))
	})
}

func TestHandleCertDiscoverExplainsWhyItIsUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/cert_discover_new", nil)

	handleCertDiscover(c)

	assert.Equal(t, http.StatusNotImplemented, recorder.Code)
	assert.Contains(t, recorder.Body.String(), "does not support certificate discovery")
}

func TestHandleDomainIssueAnswersWithAnErrorFrame(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/domain/:name/cert", handleDomainIssue)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)

	header := http.Header{"Origin": []string{server.URL}}
	ws, _, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http")+"/api/domain/example.com/cert", header)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ws.Close() })

	var frame struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	require.NoError(t, ws.ReadJSON(&frame))
	assert.Equal(t, "error", frame.Status)
	assert.Contains(t, frame.Message, "standalone agent node cannot issue")
}
