package sites

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the site management HTTP surface. It is shared by the package
// route init, the core dispatch registration and the controller artifact.
var httpRoutes = []routereg.Route{
	{Method: http.MethodGet, Path: "/sites", Handler: GetSiteList},
	{Method: http.MethodGet, Path: "/sites/:name", Handler: GetSite},
	{Method: http.MethodGet, Path: "/sites/:name/logs", Handler: GetSiteLogs},
	{Method: http.MethodGet, Path: "/site_inventory", Handler: GetSiteInventory},
	{Method: http.MethodGet, Path: "/node_inventory", Handler: GetNodeInventory},

	// Site navigation reads expose the core in-memory site-check state, so they
	// stay core-owned. The mutations below write the configuration and can be
	// served by the artifact.
	{Method: http.MethodGet, Path: "/site_navigation", Handler: GetSiteNavigation, CoreOwned: true},
	{Method: http.MethodGet, Path: "/site_navigation/status", Handler: GetSiteNavigationStatus, CoreOwned: true},
	{Method: http.MethodGet, Path: "/site_navigation/health_check/:id", Handler: GetHealthCheck},
	// The request body controls the outbound destination, so this is an
	// arbitrary-fetch primitive. Demo visitors do not get one.
	{Method: http.MethodPost, Path: "/site_navigation/test_health_check/:id",
		Handler: TestHealthCheck, Secure: true, Demo: true},

	{Method: http.MethodPut, Path: "/sites", Handler: BatchUpdateSites, Secure: true},
	{Method: http.MethodPost, Path: "/site_import", Handler: ImportSite, Secure: true},
	{Method: http.MethodPost, Path: "/snippet_import", Handler: ImportSnippet, Secure: true},
	{Method: http.MethodPost, Path: "/access_list_import", Handler: ImportAccessList, Secure: true},
	{Method: http.MethodPost, Path: "/stream_import", Handler: ImportStream, Secure: true},
	// Certificate import, auto-cert enrollment and HTTPS onboarding own
	// certificate material, which stays controller-side until the cert-store
	// node ownership lands. The node module skips them.
	{Method: http.MethodPost, Path: "/certificate_import", Handler: ImportCertificate, Secure: true, NodeExcluded: true},
	{Method: http.MethodPost, Path: "/sites/:name/advance", Handler: DomainEditByAdvancedMode, Secure: true},
	{Method: http.MethodPost, Path: "/auto_cert/:name", Handler: AddDomainToAutoCert, Secure: true, NodeExcluded: true},
	{Method: http.MethodDelete, Path: "/auto_cert/:name", Handler: RemoveDomainFromAutoCert, Secure: true, NodeExcluded: true},
	{Method: http.MethodPost, Path: "/site_navigation/order", Handler: UpdateSiteOrder, Secure: true},
	{Method: http.MethodPost, Path: "/site_navigation/health_check/:id",
		Handler: UpdateHealthCheck, Secure: true, Demo: true},
	{Method: http.MethodPut, Path: "/site_navigation/health_check/sync",
		Handler: SyncHealthCheck, Secure: true, Demo: true},

	// batch enable sites
	{Method: http.MethodPost, Path: "/sites/batch/enable", Handler: BatchEnableSites, Secure: true},
	// batch disable sites
	{Method: http.MethodPost, Path: "/sites/batch/disable", Handler: BatchDisableSites, Secure: true},
	// batch enable maintenance mode for sites
	{Method: http.MethodPost, Path: "/sites/batch/maintenance", Handler: BatchEnableMaintenanceSites, Secure: true},
	// rename site
	{Method: http.MethodPost, Path: "/sites/:name/rename", Handler: RenameSite, Secure: true},
	// enable site
	{Method: http.MethodPost, Path: "/sites/:name/enable", Handler: EnableSite, Secure: true},
	// disable site
	{Method: http.MethodPost, Path: "/sites/:name/disable", Handler: DisableSite, Secure: true},
	// save site
	{Method: http.MethodPost, Path: "/sites/:name", Handler: SaveSite, Secure: true},
	// delete site
	{Method: http.MethodDelete, Path: "/sites/:name", Handler: DeleteSite, Secure: true},
	// duplicate site
	{Method: http.MethodPost, Path: "/sites/:name/duplicate", Handler: DuplicateSite, Secure: true},
	// enable maintenance mode for site
	{Method: http.MethodPost, Path: "/sites/:name/maintenance", Handler: EnableMaintenanceSite, Secure: true},
	// HTTPS onboarding pre-flight check. It probes the local challenge port
	// and resolves DNS, so demo visitors do not get it.
	{Method: http.MethodPost, Path: "/sites/:name/https/check",
		Handler: CheckSiteHTTPS, Secure: true, Demo: true, NodeExcluded: true},
}

// InitRouter registers the site routes with the builtin gates.
func InitRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the site routes with the builtin gates for the
// core router. wrap selects the artifact dispatch for a local full node.
func RegisterCoreHTTP(r *gin.RouterGroup, wrap func(gin.HandlerFunc) gin.HandlerFunc) {
	routereg.RegisterCore(r, httpRoutes, wrap)
}

// RegisterArtifactHTTP registers the routes the controller artifact serves.
func RegisterArtifactHTTP(r *gin.RouterGroup) {
	routereg.RegisterArtifact(r, httpRoutes)
}

// RegisterNodeHTTP registers the record and file routes the node module serves.
// It skips the core-owned routes and the controller-side certificate routes.
func RegisterNodeHTTP(r *gin.RouterGroup) {
	routereg.RegisterNode(r, httpRoutes)
}

// InitWebSocketRouter registers the site WebSocket endpoints (site navigation
// and HTTPS onboarding).
//
// It must be mounted on the WebSocket router group (AuthRequiredWS + ProxyWs).
// Browsers cannot attach an Authorization header to a WebSocket handshake, so
// the token travels in the query string and only AuthRequiredWS accepts it.
// Mounting this route on the plain HTTP group made every handshake fail with
// "Authorization failed" before any token was read (issue #1793).
func InitWebSocketRouter(r *gin.RouterGroup) {
	// Initialize WebSocket notifications for site checking
	InitWebSocketNotifications()

	r.GET("site_navigation_ws", SiteNavigationWebSocket)

	// HTTPS onboarding issues a certificate from a real ACME CA and rewrites
	// the site configuration, so it needs a secure session and stays closed
	// in demo mode, like the certificate issuance websocket.
	o := r.Group("", middleware.RequireSecureSession(), middleware.RejectInDemo())
	{
		o.GET("sites/:name/https", EnableSiteHTTPS)
	}
}
