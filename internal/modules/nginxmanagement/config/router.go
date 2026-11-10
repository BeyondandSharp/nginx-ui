package config

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the configuration browser and editor HTTP surface.
var httpRoutes = []routereg.Route{
	{Method: http.MethodGet, Path: "/config_base_path", Handler: GetBasePath},
	{Method: http.MethodGet, Path: "/configs", Handler: GetConfigs},
	{Method: http.MethodGet, Path: "/config", Handler: GetConfig},
	{Method: http.MethodPost, Path: "/configs", Handler: AddConfig, Secure: true},
	{Method: http.MethodPost, Path: "/config", Handler: EditConfig, Secure: true},
	{Method: http.MethodPost, Path: "/config_mkdir", Handler: Mkdir, Secure: true},
	{Method: http.MethodPost, Path: "/config_rename", Handler: Rename, Secure: true},
	{Method: http.MethodPost, Path: "/config_delete", Handler: DeleteConfig, Secure: true},
	{Method: http.MethodPost, Path: "/config_sync_batch", Handler: SyncConfigBatch, Secure: true},
	{Method: http.MethodPost, Path: "/config_sync_directory", Handler: SyncConfigDirectory, Secure: true},
	{Method: http.MethodGet, Path: "/config_histories", Handler: GetConfigHistory},
}

// InitRouter registers the configuration routes with the builtin gates.
func InitRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the configuration routes for the core router.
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
