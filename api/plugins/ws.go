package plugins

import (
	"bufio"
	"context"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func WebSocket(c *gin.Context) {
	WebSocketForModule(c, c.Param("name"))
}

// WebSocketForModule upgrades the request and pipes it to the named module.
func WebSocketForModule(c *gin.Context, name string) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if !h.Permission(name, "websocket") {
		c.JSON(http.StatusForbidden, gin.H{"message": "plugin lacks the websocket permission"})
		return
	}
	entry, err := h.Executable(name)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	upgrader := websocket.Upgrader{CheckOrigin: middleware.CheckWebSocketOrigin}
	ws, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	defer ws.Close()

	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, entry)
	cmd.Env = append(os.Environ(), "NGINX_UI_PLUGIN="+name)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 8<<20)
		for scanner.Scan() {
			_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := ws.WriteMessage(websocket.TextMessage, scanner.Bytes()); err != nil {
				cancel()
				return
			}
		}
	}()

	for {
		_, message, err := ws.ReadMessage()
		if err != nil {
			break
		}
		if _, err := stdin.Write(append(message, '\n')); err != nil {
			break
		}
	}
	cancel()
}
