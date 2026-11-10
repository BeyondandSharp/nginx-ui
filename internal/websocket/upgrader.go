// Package websocket owns the WebSocket upgrade defaults shared by the
// controller, its builtin modules and the external controller artifacts.
package websocket

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
	gorillaws "github.com/gorilla/websocket"
)

// Upgrader accepts browser connections from the origins the WebSocket origin
// middleware allows, with the buffer sizes the controller always used.
var Upgrader = gorillaws.Upgrader{
	CheckOrigin:     middleware.CheckWebSocketOrigin,
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
}

// Upgrade upgrades c's HTTP connection to a WebSocket using Upgrader.
func Upgrade(c *gin.Context) (*gorillaws.Conn, error) {
	return Upgrader.Upgrade(c.Writer, c.Request, nil)
}
