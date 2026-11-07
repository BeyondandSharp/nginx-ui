package certstore

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the certificate store and its basic management routes.
func InitRouter(r *gin.RouterGroup) {
	r.GET("certs", GetCertList)
	r.GET("certs/:id", GetCert)
	r.POST("certs/:id/download", DownloadCert)
	r.POST("cert_recommendation", RecommendCert)
	o := r.Group("", middleware.RequireSecureSession())
	{
		o.POST("certs", AddCert)
		o.POST("certs/:id", ModifyCert)
		o.DELETE("certs/:id", RemoveCert)
		o.POST("cert_import", ImportExistingCert)
		o.POST("cert_discover_new", DiscoverNewCerts)
		o.POST("cert_parse_archive", ParseCertificateArchive)
		o.PUT("cert_sync", SyncCertificate)
		o.POST("self_signed_cert", GenerateSelfSignedCert)
		o.POST("self_signed_cert/:id", ModifySelfSignedCert)
	}
}

// InitWebSocketRouter registers revocation, which talks to a real ACME CA and
// therefore stays closed in demo mode.
func InitWebSocketRouter(r *gin.RouterGroup) {
	o := r.Group("", middleware.RequireSecureSession(), middleware.RejectInDemo())
	o.GET("certs/:id/revoke", RevokeCert)
}
