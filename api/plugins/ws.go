package plugins

import (
	"bufio"
	"context"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/helper"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func WebSocket(c *gin.Context) {
	WebSocketForModule(c, c.Param("name"))
}

// moduleWebSocketEnv builds the environment of an artifact WebSocket process.
// A module that serves several endpoints needs to know which one the client
// opened, so the original request path and raw query travel with the process.
// The read-only service-token flag is exported too, because a module handler
// cannot read the Gin context.
func moduleWebSocketEnv(c *gin.Context, name string) []string {
	env := append(os.Environ(),
		"NGINX_UI_PLUGIN="+name,
		"NGINX_UI_PLUGIN_PATH="+c.Request.URL.Path,
		"NGINX_UI_PLUGIN_QUERY="+c.Request.URL.RawQuery,
	)
	if internalmcp.IsReadOnlyServiceTokenRequest(c) {
		env = append(env, "NGINX_UI_PLUGIN_READ_ONLY_TOKEN=1")
	}
	// A module that records who caused an operation (the AI code completion
	// request carries the user id for its per-user cancellation) cannot read
	// the Gin context, so the authenticated user travels with the process.
	if user, ok := c.Get("user"); ok {
		if current, ok := user.(*model.User); ok && current != nil {
			env = append(env, "NGINX_UI_PLUGIN_USER_ID="+strconv.FormatUint(current.ID, 10))
		}
	}
	return env
}

// WebSocketForModule upgrades the request and pipes it to the named module.
//
// A module-level feature flag cannot reject the handshake: the connection is
// already upgraded when the process starts. A module that refuses to serve
// must close the connection without a frame, which is the documented
// difference from an in-core handler; an uninstalled or disabled module is
// rejected by the dispatcher before this function runs.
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

	// The artifact cannot send pings through the raw pipe, so the gateway
	// keeps the same keepalive the builtin WebSocket handlers used: a ping
	// every 30s, a 60s pong wait and a read deadline refreshed by every pong
	// and every message. A silent peer then ends the process instead of
	// holding it forever.
	keepalive := helper.StartWebSocketKeepalive(ws)
	defer keepalive.Stop()

	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, entry)
	// A WebSocket process gets the same storage grants an HTTP action receives
	// through the host, plus the request context below.
	cmd.Env = append(moduleWebSocketEnv(c, name), moduleStorageEnv(name)...)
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
			_ = ws.SetWriteDeadline(time.Now().Add(helper.WebSocketWriteWait))
			if err := ws.WriteMessage(websocket.TextMessage, scanner.Bytes()); err != nil {
				cancel()
				return
			}
		}
	}()

	for {
		_, message, err := keepalive.ReadMessage()
		if err != nil {
			break
		}
		if _, err := stdin.Write(append(message, '\n')); err != nil {
			break
		}
	}
	cancel()
}
