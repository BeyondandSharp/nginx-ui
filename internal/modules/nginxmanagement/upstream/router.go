package upstream

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the upstream management HTTP surface.
var httpRoutes = []routereg.Route{
	// The availability snapshot and the socket list read the core availability
	// checker and the config-scanner index held by the running core process, so
	// they stay core-owned. The managed upstream files are read from disk by
	// the artifact.
	{Method: http.MethodGet, Path: "/upstream/availability", Handler: GetAvailability, CoreOwned: true},
	{Method: http.MethodGet, Path: "/upstream/sockets", Handler: GetSocketList, CoreOwned: true},
	{Method: http.MethodGet, Path: "/upstream/health_check/status", Handler: GetHealthCheckStatus},

	// Standalone upstream groups managed by Nginx UI.
	{Method: http.MethodGet, Path: "/upstreams", Handler: ListManagedUpstreams},
	{Method: http.MethodGet, Path: "/upstreams/:name", Handler: GetManagedUpstream},
	{Method: http.MethodPost, Path: "/upstream/preview", Handler: PreviewManagedUpstream},

	{Method: http.MethodPut, Path: "/upstream/socket/:socket", Handler: UpdateSocketConfig, Secure: true},
	{Method: http.MethodPost, Path: "/upstreams", Handler: CreateManagedUpstream, Secure: true},
	{Method: http.MethodPost, Path: "/upstreams/:name", Handler: UpdateManagedUpstream, Secure: true},
	{Method: http.MethodDelete, Path: "/upstreams/:name", Handler: DeleteManagedUpstream, Secure: true},
	{Method: http.MethodPost, Path: "/upstream/server_state", Handler: SetUpstreamServerState, Secure: true},
	{Method: http.MethodPost, Path: "/upstream/convert", Handler: ConvertSiteUpstream, Secure: true},
}

// InitHTTPRouter registers the upstream HTTP routes with the builtin gates.
func InitHTTPRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the upstream HTTP routes for the core router.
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

func InitWebSocketRouter(r *gin.RouterGroup) {
	r.GET("/upstream/availability_ws", AvailabilityWebSocket)
}
