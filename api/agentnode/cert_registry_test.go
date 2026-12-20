package agentnode_test

import (
	"testing"

	agentnodeapi "github.com/0xJacky/Nginx-UI/api/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/router"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy/logger"
)

// certDispatchRoutes is every route the certificate pages send while the
// selected node is a standalone agent. Each one must be answered by the
// controller itself; a missing entry would fall through to the node and 404.
var certDispatchRoutes = []string{
	// List, detail, edit, renewal switch, download and deletion.
	"GET /api/certs",
	"GET /api/certs/:id",
	"POST /api/certs",
	"POST /api/certs/:id",
	"DELETE /api/certs/:id",
	"POST /api/certs/:id/auto_renewal",
	"POST /api/certs/:id/download",
	"POST /api/cert_recommendation",
	"POST /api/cert_import",
	"POST /api/cert_discover_new",
	"POST /api/cert_parse_archive",
	"POST /api/self_signed_cert",
	"POST /api/self_signed_cert/:id",
	// DNS providers and credentials.
	"GET /api/certificate/dns_providers",
	"GET /api/certificate/dns_provider/:code",
	"GET /api/certificate/challenge_methods",
	"GET /api/dns_credentials",
	"GET /api/dns_credentials/:id",
	"POST /api/dns_credentials",
	"POST /api/dns_credentials/:id",
	"DELETE /api/dns_credentials/:id",
	// ACME users.
	"GET /api/acme_users",
	"GET /api/acme_users/:id",
	"POST /api/acme_users",
	"POST /api/acme_users/:id",
	"DELETE /api/acme_users/:id",
	"PATCH /api/acme_users/:id",
	"POST /api/acme_users/:id/register",
	// Deployment targets.
	"GET /api/cert_deploy_targets",
	"GET /api/cert_deploy_targets/:id",
	"POST /api/cert_deploy_targets",
	"POST /api/cert_deploy_targets/:id",
	"DELETE /api/cert_deploy_targets/:id",
	"PATCH /api/cert_deploy_targets/:id",
	"GET /api/cert_deploy_targets/kinds",
	"GET /api/cert_deploy_targets/:id/deployments",
	"GET /api/certs/:id/deploy_targets",
	"POST /api/cert_deploy_targets/test",
	"POST /api/cert_deploy_targets/:id/deploy",
	"POST /api/certs/:id/deploy",
	// WebSocket: revocation and the refused node-side issuance.
	"GET /api/certs/:id/revoke",
	"GET /api/domain/:name/cert",
}

// certProxiedRoutes are the certificate primitives an agent serves itself.
// Registering one of them would change the semantics of the node-side flow.
var certProxiedRoutes = []string{
	"POST /api/cert_sync/paths",
	"PUT /api/cert_sync",
	"DELETE /api/cert_sync",
	// The controller answers this one locally anyway (skipNodeProxy); the
	// dispatch table does not need it.
	"GET /api/nodes/:id/domain/:name/cert",
}

// certControllerRoutes are certificate-page requests that need no agent
// primitive but must still be answered by the controller on a standalone agent
// (the plugin list drives the DNS-01 provider form, and a controller with no
// DNS-01 plugin would otherwise make the form request a route the agent 404s).
var certControllerRoutes = []string{
	"GET /api/plugins",
	"GET /api/plugins/webapp",
}

// TestCertDispatchRegistryCoversCertificatePage pins the certificate dispatch
// table: every request of the certificate page is handled by the controller and
// the certificate primitives keep being proxied.
func TestCertDispatchRegistryCoversCertificatePage(t *testing.T) {
	logger.Init("fatal")
	gin.SetMode(gin.TestMode)

	agentnodeapi.Register()

	registrations := make(map[string]agentnode.Registration)
	for _, registration := range agentnode.Registrations() {
		registrations[registration.Method+" "+registration.Route] = registration
	}

	for _, route := range certDispatchRoutes {
		registration, ok := registrations[route]
		require.True(t, ok, "the certificate page calls %s, which is not handled locally", route)
		assert.Equal(t, agentnode.UICapAcme, registration.Capability, route)
	}
	for _, route := range certProxiedRoutes {
		assert.NotContains(t, registrations, route, "%s must keep being handled by the node", route)
	}
	for _, route := range certControllerRoutes {
		registration, ok := registrations[route]
		require.True(t, ok, "%s must be handled by the controller", route)
		assert.Empty(t, registration.Capability, route)
	}

	// The same requests must exist in the proxied router tables, otherwise the
	// request would never reach the dispatch middleware.
	mounted := certMountedProxyRoutes(t)
	for _, route := range certDispatchRoutes {
		assert.Contains(t, mounted, route, "dispatch is registered for a route the node proxy does not mount")
	}
	for _, route := range certControllerRoutes {
		assert.Contains(t, mounted, route, "dispatch is registered for a route the node proxy does not mount")
	}
}

// certMountedProxyRoutes mounts the proxied routers on a throwaway engine so
// the test can compare the dispatch table with the actual route table.
func certMountedProxyRoutes(t *testing.T) map[string]bool {
	t.Helper()
	engine := gin.New()
	group := engine.Group("/api")
	for _, register := range router.ProxiedRouters {
		register(group)
	}
	for _, register := range router.ProxiedWebSocketRouters {
		register(group)
	}
	mounted := make(map[string]bool, len(engine.Routes()))
	for _, route := range engine.Routes() {
		mounted[route.Method+" "+route.Path] = true
	}
	return mounted
}
