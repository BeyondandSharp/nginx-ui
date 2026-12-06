package router

import (
	"net/http"

	accesslist "github.com/0xJacky/Nginx-UI/api/access_list"
	agentapi "github.com/0xJacky/Nginx-UI/api/agent"
	"github.com/0xJacky/Nginx-UI/api/analytic"
	"github.com/0xJacky/Nginx-UI/api/audit"
	"github.com/0xJacky/Nginx-UI/api/backup"
	"github.com/0xJacky/Nginx-UI/api/blocklist"
	"github.com/0xJacky/Nginx-UI/api/cert_deploy"
	"github.com/0xJacky/Nginx-UI/api/certificate"
	"github.com/0xJacky/Nginx-UI/api/cluster"
	"github.com/0xJacky/Nginx-UI/api/config"
	dnsapi "github.com/0xJacky/Nginx-UI/api/dns"
	"github.com/0xJacky/Nginx-UI/api/event"
	"github.com/0xJacky/Nginx-UI/api/geolite"
	"github.com/0xJacky/Nginx-UI/api/ingress"
	"github.com/0xJacky/Nginx-UI/api/nginx"
	nginxLog "github.com/0xJacky/Nginx-UI/api/nginx_log"
	pluginapi "github.com/0xJacky/Nginx-UI/api/plugin"
	"github.com/0xJacky/Nginx-UI/api/public"
	"github.com/0xJacky/Nginx-UI/api/settings"
	"github.com/0xJacky/Nginx-UI/api/sites"
	snippetapi "github.com/0xJacky/Nginx-UI/api/snippet"
	"github.com/0xJacky/Nginx-UI/api/streams"
	"github.com/0xJacky/Nginx-UI/api/system"
	templateapi "github.com/0xJacky/Nginx-UI/api/template"
	"github.com/0xJacky/Nginx-UI/api/terminal"
	"github.com/0xJacky/Nginx-UI/api/upstream"
	"github.com/0xJacky/Nginx-UI/api/upstream_discovery"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

// InitAgentRouter mounts the routes served by an agent. An agent exposes the
// node-side nginx capabilities to controllers authenticated with node
// credentials: nginx control, sites, streams, configuration, snippets,
// upstreams, certificates and ACME, DNS, certificate deployment, access
// control, blocklists, ingress, nginx logs, plugins, automatic backups,
// namespaces, GeoLite data, upstream discovery and upgrades.
//
// Controller-only features stay off this router: there is no UI, login,
// installation, user, Host SSH, LLM, MCP, license, notification or external
// notification route, and no node proxy, so an agent never forwards a
// request to another instance.
func InitAgentRouter() {
	r := cosy.GetEngine()

	r.GET("/healthz", public.Healthz)

	// Must run before anything that reads the client IP, including audit.
	r.Use(middleware.UnixPeerAddr())
	r.Use(audit.LoggingMiddleware())
	r.Use(middleware.ScopedBodyLimit())

	if err := configureTrustedProxies(r); err != nil {
		logger.Fatalf("Configure trusted proxies: %v", err)
	}

	r.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"message": "not found"})
	})

	// Every REST route on an agent requires a node principal and never
	// forwards the request. RequireNodePrincipal also rejects a controller
	// user's JWT even if it is otherwise valid.
	api := r.Group("/api", middleware.AuthRequired(), middleware.RequireNodePrincipal())
	{
		agentapi.InitRouter(api)
		analytic.InitRouter(api)
		nginx.InitRouter(api)
		sites.InitRouter(api)
		streams.InitRouter(api)
		config.InitRouter(api)
		snippetapi.InitRouter(api)
		// Site templates are embedded in the node binary; the site wizard and
		// quick setup use them on the selected node.
		templateapi.InitRouter(api)
		accesslist.InitRouter(api)
		certificate.InitCertificateRouter(api)
		certificate.InitDNSCredentialRouter(api)
		certificate.InitAcmeUserRouter(api)
		cert_deploy.InitRouter(api)
		blocklist.InitRouter(api)
		dnsapi.InitRouter(api)
		ingress.InitRouter(api)
		nginxLog.InitRouter(api)
		upstream.InitHTTPRouter(api)
		upstream_discovery.InitRouter(api)
		pluginapi.InitRouter(api)
		pluginapi.InitSyncRouter(api)
		pluginapi.InitMarketplaceRouter(api)
		backup.InitAutoBackupRouter(api)
		settings.InitRouter(api)
		// system.InitPrivateRouter carries the upgrade API along with stats,
		// self-check, port scan and restart.
		system.InitPrivateRouter(api)
		// Namespace management lives on the node; the node CRUD routes inside
		// cluster.InitRouter require an interactive administrator and are
		// refused for a node principal, which is expected.
		cluster.InitRouter(api)
		// Keep the credential relationship routes the controller uses to pair
		// and rotate its node credential.
		cluster.InitNodeRouter(api)
		api.GET("/geolite/status", geolite.GetStatus)
	}

	// WebSocket handshakes cannot carry an Authorization header, so they use
	// AuthRequiredWS and require a node principal too. ProxyWs is deliberately
	// absent: an agent serves these sockets itself.
	ws := r.Group("/api", middleware.AuthRequiredWS(), middleware.RequireNodePrincipal())
	{
		analytic.InitWebSocketRouter(ws)
		nginx.InitWebSocketRouter(ws)
		sites.InitWebSocketRouter(ws)
		upstream.InitWebSocketRouter(ws)
		event.InitRouter(ws)
		certificate.InitCertificateWebSocketRouter(ws)
		nginxLog.InitWebSocketRouter(ws)
		// system.InitWebSocketRouter carries the upgrade perform socket along
		// with the self-check probe.
		system.InitWebSocketRouter(ws)
		ws.GET("/geolite/download", geolite.DownloadGeoLiteDB)
	}

	// The terminal applies its own gates before serving a PTY; on an agent
	// that request is signed by the controller and runs here directly.
	terminal.InitRouter(ws)
}
