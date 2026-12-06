package agentnode

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/api/nginx"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
)

// registerNgxRoutes registers the nginx configuration generation endpoints the
// controller answers itself for a standalone agent node. Building, tokenizing
// and formatting are pure functions, so the handlers of api/nginx are reused
// unchanged and the response is identical to the local instance's.
func registerNgxRoutes() {
	agentnode.Register(http.MethodPost, "/api/ngx/build_config", agentnode.UICapSites,
		nginx.BuildNginxConfig)
	agentnode.Register(http.MethodPost, "/api/ngx/tokenize_config", agentnode.UICapSites,
		nginx.TokenizeNginxConfig)
	agentnode.Register(http.MethodPost, "/api/ngx/format_code", agentnode.UICapSites,
		nginx.FormatNginxConfig)
}
