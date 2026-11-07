package auditmodule

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAuditModuleActionsListsRecordedActions(t *testing.T) {
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	moduleaudit.Record("dns-node", "dns.records.list")
	moduleaudit.Record("acme-node", "acme.issue")

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	InitRouter(engine.Group("/api"))

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/audit/module-actions?limit=10", nil))
	require.Equal(t, http.StatusOK, recorder.Code)

	var payload struct {
		Audits []moduleaudit.Entry `json:"audits"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.Len(t, payload.Audits, 2)
	require.Equal(t, "acme.issue", payload.Audits[0].Action)
}
