package plugins

import (
	"net/http"
	"net/http/httptest"
	"testing"

	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestModuleWebSocketEnvExportsRequestContext covers a module that serves
// several WebSocket endpoints: the artifact process must see the original path
// and query, plus the read-only service-token flag it cannot read from Gin.
func TestModuleWebSocketEnvExportsRequestContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/analytic/nodes?node_id=7&limit=5", nil)

	env := moduleWebSocketEnv(context, "metrics-display")
	require.Contains(t, env, "NGINX_UI_PLUGIN=metrics-display")
	require.Contains(t, env, "NGINX_UI_PLUGIN_PATH=/api/analytic/nodes")
	require.Contains(t, env, "NGINX_UI_PLUGIN_QUERY=node_id=7&limit=5")
	require.NotContains(t, env, "NGINX_UI_PLUGIN_READ_ONLY_TOKEN=1")

	context.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
		Scopes: []string{model.APITokenScopeRead},
	})
	env = moduleWebSocketEnv(context, "metrics-display")
	require.Contains(t, env, "NGINX_UI_PLUGIN_READ_ONLY_TOKEN=1")
}
