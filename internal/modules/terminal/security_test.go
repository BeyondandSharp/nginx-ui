package terminalmodule

import (
	"net/http"
	"net/http/httptest"
	"testing"

	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// newTerminalRouter mounts the PTY route with the caller gates the controller
// keeps and a stub handler, so a test can tell whether a request reached the
// handler selection. The production registration lives in router/routers.go
// and passes the runtime-proxy/artifact wrapper here.
func newTerminalRouter(authenticate gin.HandlerFunc, handler gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)

	router := gin.New()
	InitRouter(router.Group("/", authenticate), handler)
	return router
}

func servePty(router http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/pty", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder
}

func otpUser() *model.User {
	return &model.User{
		Model:     model.Model{ID: 1},
		Name:      "otp",
		Status:    true,
		OTPSecret: []byte("otp-enabled"),
	}
}

func reachedHandler() (gin.HandlerFunc, *bool) {
	served := false
	return func(c *gin.Context) {
		served = true
		c.Status(http.StatusNoContent)
	}, &served
}

func TestTerminalRequiresSecureSessionForOTPUser(t *testing.T) {
	handler, served := reachedHandler()
	router := newTerminalRouter(func(c *gin.Context) {
		c.Set("user", otpUser())
		c.Next()
	}, handler)

	require.Equal(t, http.StatusUnauthorized, servePty(router).Code)
	require.False(t, *served, "a request without a secure session reached the handler")
}

// A controller must verify its own user's secure session before it proxies the
// terminal to a child node. ProxyWs would reach for the database here, so an
// unverified request has to be stopped before it.
func TestTerminalChecksSecureSessionBeforeProxying(t *testing.T) {
	handler, served := reachedHandler()
	router := newTerminalRouter(func(c *gin.Context) {
		c.Set("user", otpUser())
		c.Set("ProxyNodeID", "1")
		c.Next()
	}, handler)

	require.Equal(t, http.StatusUnauthorized, servePty(router).Code)
	require.False(t, *served, "an unverified proxied request reached the handler")
}

// On the child node the proxied request is signed as that node. It must pass
// the gates and reach the handler selection; the wrapper (tested in
// router/terminal_externalization_test.go) picks the artifact there.
func TestTerminalAcceptsProxiedNodeRequest(t *testing.T) {
	handler, served := reachedHandler()
	router := newTerminalRouter(func(c *gin.Context) {
		c.Set(nodeauth.GinPrincipalKey, &nodeauth.Principal{
			CredentialID: "credential",
			AuthMethod:   model.NodeAuthMethodPaired,
		})
		c.Next()
	}, handler)

	require.Equal(t, http.StatusNoContent, servePty(router).Code)
	require.True(t, *served, "a signed node request did not reach the handler")
}

func TestTerminalRejectsServiceToken(t *testing.T) {
	handler, served := reachedHandler()
	router := newTerminalRouter(func(c *gin.Context) {
		c.Set(internalmcp.ServiceTokenPrincipalKey, &internalmcp.ServiceTokenPrincipal{
			Name:   "writer",
			Scopes: []string{model.APITokenScopeWrite},
		})
		c.Next()
	}, handler)

	require.Equal(t, http.StatusForbidden, servePty(router).Code)
	require.False(t, *served, "a service token reached the handler")
}
