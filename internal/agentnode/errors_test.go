package agentnode

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeAgentFailure relays an agent error body the way an api/agentnode handler
// does and returns the HTTP status and the decoded response.
func writeAgentFailure(t *testing.T, node *model.Node, status int, body string) (int, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	WriteError(c, responseFailure(node, status, []byte(body)))
	return recorder.Code, recorder.Body.String()
}

func TestWriteErrorExpandsAgentErrorParams(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 1}, Name: "agent"}

	status, body := writeAgentFailure(t, node, http.StatusUnprocessableEntity,
		`{"scope":"nginx","code":50000,"message":"nginx error: {0}","params":["nginx: [emerg] unexpected end of file in /srv/nginx/sites-available/app:3"]}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, body, "nginx: [emerg] unexpected end of file in /srv/nginx/sites-available/app:3")
	assert.NotContains(t, body, "{0}")
}

func TestWriteErrorKeepsMessageWithoutParams(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 1}, Name: "agent"}

	status, body := writeAgentFailure(t, node, http.StatusUnprocessableEntity,
		`{"scope":"nginx","code":50000,"message":"nginx error: {0}"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, body, "nginx error: {0}")
}

func TestWriteErrorKeepsOutOfRangePlaceholders(t *testing.T) {
	node := &model.Node{Model: model.Model{ID: 1}, Name: "agent"}

	status, body := writeAgentFailure(t, node, http.StatusUnprocessableEntity,
		`{"scope":"nginx","code":50000,"message":"first: {0}; second: {1}; third: {2}","params":["one"]}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, body, "first: one; second: {1}; third: {2}")
}

func TestExpandErrorParamsFollowsCosySemantics(t *testing.T) {
	// cosy replaces the first occurrence of a placeholder per parameter.
	assert.Equal(t, "a X b {0}", expandErrorParams("a {0} b {0}", []string{"X"}))
	assert.Equal(t, "a {1}", expandErrorParams("a {1}", nil))
	assert.Equal(t, "a {}", expandErrorParams("a {}", []string{"X"}))
	assert.Equal(t, "  ", expandErrorParams(" {0} ", []string{""}))
}

func TestAgentErrorMessageIgnoresInvalidBody(t *testing.T) {
	assert.Empty(t, agentErrorMessage(nil))
	assert.Empty(t, agentErrorMessage([]byte("not json")))
	assert.Empty(t, agentErrorMessage([]byte(`{"scope":"nginx"}`)))
}

func TestAgentErrorMessageExtractsNestedParams(t *testing.T) {
	var payload struct {
		Message string   `json:"message"`
		Params  []string `json:"params"`
	}
	require.NoError(t, json.Unmarshal([]byte(`{"message":"nginx error: {0}","params":["line 3"]}`), &payload))
	assert.Equal(t, "nginx error: line 3", expandErrorParams(payload.Message, payload.Params))
}
