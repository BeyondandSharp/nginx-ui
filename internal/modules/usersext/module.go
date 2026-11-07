// Package usersext is the built-in users-ext module. It adds external identity
// providers on top of the local accounts owned by users-base: OIDC and
// CASdoor sign-in, plus their login redirects.
package usersext

import (
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modules/usersbase"
	"github.com/gin-gonic/gin"
)

// Name is the stable module name used by the host and the registry.
const Name = "users-ext"

// Module is the built-in users-ext module.
type Module struct{}

// New returns the users-ext module.
func New() *Module {
	return &Module{}
}

// Manifest describes the users-ext module to the host. It depends on
// users-base: external identities map onto local accounts.
func (Module) Manifest() agentapi.ModuleManifest {
	return agentapi.ModuleManifest{
		Name:         Name,
		Version:      "1.0.0",
		APIVersion:   "builtin.v1",
		Runtime:      "builtin",
		Builtin:      true,
		Permissions:  []string{"http"},
		Dependencies: []string{usersbase.Name},
	}
}

// Mount registers the external identity routes. They are public because a
// provider redirects the browser back before a session exists.
func (Module) Mount(points coremodules.MountPoints) {
	InitPublicRouter(points.Public)
}

// InitPublicRouter registers the OIDC and CASdoor endpoints.
func InitPublicRouter(r gin.IRouter) {
	r.GET("/casdoor_uri", GetCasdoorUri)
	r.POST("/casdoor_callback", CasdoorCallback)

	r.GET("/oidc_uri", GetOIDCUri)
	r.GET("/oidc_callback", OIDCCallback)
	r.POST("/oidc_callback", OIDCCallback)
}
