package certstore

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the auxiliary certificate store routes that still run in
// the cert-store controller artifact: certificate recommendation, SSL
// directory discovery and archive parsing.
//
// The certificate record surface moved to the cert-store-node module: list,
// detail, download, add, modify, delete, import, sync and the self-signed
// generation/modification routes are registered explicitly in the core as
// nodehttp handlers. The artifact must not claim them, so the handlers that
// used to answer them stay compiled in the package but are no longer mounted.
func InitRouter(r *gin.RouterGroup) {
	// Recommendation only ranks stored certificate files, so it keeps the
	// legacy authentication without the secure-session step-up gate.
	r.POST("cert_recommendation", RecommendCert)
	o := r.Group("", middleware.RequireSecureSession())
	{
		o.POST("cert_discover_new", DiscoverNewCerts)
		o.POST("cert_parse_archive", ParseCertificateArchive)
	}
}

// InitWebSocketRouter registers revocation, which talks to a real ACME CA and
// therefore stays closed in demo mode.
func InitWebSocketRouter(r *gin.RouterGroup) {
	o := r.Group("", middleware.RequireSecureSession(), middleware.RejectInDemo())
	o.GET("certs/:id/revoke", RevokeCert)
}
