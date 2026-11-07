package acme

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the ACME account, DNS credential and DNS provider
// routes. Issuance is a WebSocket endpoint and mounts separately.
func InitRouter(r *gin.RouterGroup) {
	InitDNSCredentialRouter(r)
	InitAcmeUserRouter(r)
}

func InitDNSCredentialRouter(r *gin.RouterGroup) {
	r.GET("certificate/dns_providers", GetDNSProvidersList)
	r.GET("certificate/dns_provider/:code", GetDNSProvider)
	r.GET("dns_credentials", GetDnsCredentialList)
	r.GET("dns_credentials/:id", GetDnsCredential)
	o := r.Group("", middleware.RequireSecureSession())
	{
		o.POST("dns_credentials", AddDnsCredential)
		o.POST("dns_credentials/:id", EditDnsCredential)
		o.DELETE("dns_credentials/:id", DeleteDnsCredential)
	}
}

// InitIssuanceWebSocketRouter registers certificate issuance. It talks to a
// real ACME CA, so it stays closed in demo mode.
func InitIssuanceWebSocketRouter(r *gin.RouterGroup) {
	o := r.Group("", middleware.RequireSecureSession(), middleware.RejectInDemo())
	o.GET("domain/:name/cert", IssueCert)
}

func InitAcmeUserRouter(r *gin.RouterGroup) {
	r.GET("acme_users", GetAcmeUserList)
	r.GET("acme_users/:id", GetAcmeUser)
	o := r.Group("", middleware.RequireSecureSession())
	{
		o.POST("acme_users", CreateAcmeUser)
		o.POST("acme_users/:id", ModifyAcmeUser)
		// Registration creates an account on the upstream CA and rotation
		// changes its key there.
		o.POST("acme_users/:id/register", middleware.RejectInDemo(), RegisterAcmeUser)
		o.POST("acme_users/:id/rotate", middleware.RejectInDemo(), RotateAcmeUser)
		o.DELETE("acme_users/:id", DestroyAcmeUser)
		o.PATCH("acme_users/:id", RecoverAcmeUser)
	}
}
