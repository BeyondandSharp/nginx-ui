package usersext

import "github.com/gin-gonic/gin"

// InitPublicRouter registers the external identity endpoints. They are public
// because an identity provider redirects the browser back before a session
// exists, and they are served by the users-ext controller artifact. The core
// registers the same paths on its public group and dispatches them to the
// artifact; it keeps no in-process fallback handler for this surface.
func InitPublicRouter(r gin.IRouter) {
	r.GET("/casdoor_uri", GetCasdoorUri)
	r.POST("/casdoor_callback", CasdoorCallback)

	r.GET("/oidc_uri", GetOIDCUri)
	r.GET("/oidc_callback", OIDCCallback)
	r.POST("/oidc_callback", OIDCCallback)
}
