package streams

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the stream management HTTP surface.
var httpRoutes = []routereg.Route{
	{Method: http.MethodGet, Path: "/streams", Handler: GetStreams},
	{Method: http.MethodGet, Path: "/streams/:name", Handler: GetStream},
	{Method: http.MethodPut, Path: "/streams", Handler: BatchUpdateStreams, Secure: true},
	{Method: http.MethodPost, Path: "/streams/:name", Handler: SaveStream, Secure: true},
	{Method: http.MethodPost, Path: "/streams/:name/rename", Handler: RenameStream, Secure: true},
	{Method: http.MethodPost, Path: "/streams/:name/enable", Handler: EnableStream, Secure: true},
	{Method: http.MethodPost, Path: "/streams/:name/disable", Handler: DisableStream, Secure: true},
	{Method: http.MethodDelete, Path: "/streams/:name", Handler: DeleteStream, Secure: true},
	{Method: http.MethodPost, Path: "/streams/:name/duplicate", Handler: Duplicate, Secure: true},
	{Method: http.MethodPost, Path: "/streams/:name/advance", Handler: AdvancedEdit, Secure: true},
}

// InitRouter registers the stream routes with the builtin gates.
func InitRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the stream routes for the core router.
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
