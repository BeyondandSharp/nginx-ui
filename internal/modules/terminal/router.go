package terminalmodule

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

// InitRouter registers the PTY endpoint on the controller-local WebSocket
// group. The group must not carry ProxyWs() itself: the gates run first so the
// controller checks its own user's secure session, and only then is a request
// for a child node proxied. On the child the request arrives signed as that
// node and passes straight to the handler.
//
// handler selects who serves the request; the caller in router/routers.go
// wires the runtime-agent proxy and the terminal artifact.
func InitRouter(r *gin.RouterGroup, handler gin.HandlerFunc) {
	r.GET("pty",
		middleware.RequireInteractiveUserOrProxy(),
		middleware.RequireSecureSession(),
		middleware.ProxyWs(),
		handler,
	)
}
