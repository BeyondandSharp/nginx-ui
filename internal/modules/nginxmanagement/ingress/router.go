package ingress

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/routereg"
	"github.com/gin-gonic/gin"
)

// httpRoutes is the ingress HTTP surface. Reads are served by the artifact; the
// mutations stay core-owned because ingress.Upsert/Delete enqueue work for the
// core ingress worker, which renders the files and runs a single nginx test and
// reload. A worker inside the artifact process would race the core's worker and
// lose the certificate manager the core installs at boot.
var httpRoutes = []routereg.Route{
	{Method: http.MethodGet, Path: "/ingresses", Handler: ListIngresses},
	{Method: http.MethodGet, Path: "/ingresses/:name", Handler: GetIngress},
	{Method: http.MethodPut, Path: "/ingresses", Handler: SyncIngresses, Secure: true, CoreOwned: true},
	{Method: http.MethodPut, Path: "/ingresses/:name", Handler: PutIngress, Secure: true, CoreOwned: true},
	{Method: http.MethodDelete, Path: "/ingresses/:name", Handler: DeleteIngress, Secure: true, CoreOwned: true},
	{Method: http.MethodPatch, Path: "/ingresses/:name/backends/:backend/servers",
		Handler: PatchIngressServer, Secure: true, CoreOwned: true},
	{Method: http.MethodPost, Path: "/ingresses/:name/reconcile",
		Handler: ReconcileIngress, Secure: true, CoreOwned: true},
}

// InitRouter registers the ingress routes with the builtin gates.
func InitRouter(r *gin.RouterGroup) {
	routereg.RegisterCore(r, httpRoutes, nil)
}

// RegisterCoreHTTP registers the ingress routes for the core router.
func RegisterCoreHTTP(r *gin.RouterGroup, wrap func(gin.HandlerFunc) gin.HandlerFunc) {
	routereg.RegisterCore(r, httpRoutes, wrap)
}

// RegisterArtifactHTTP registers the ingress reads the controller artifact
// serves; the mutations stay in the core process.
func RegisterArtifactHTTP(r *gin.RouterGroup) {
	routereg.RegisterArtifact(r, httpRoutes)
}
