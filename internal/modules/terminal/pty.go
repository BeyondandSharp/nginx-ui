package terminalmodule

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/moduleio"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/pty"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/pretty66/websocketproxy"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

func Pty(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		proxyRuntimePty(c)
		return
	}
	// Refuse before the upgrade. Once the connection is hijacked no HTTP status
	// can be written and the browser sees nothing but an opaque close. A demo
	// node exposes no PTY at all; its frontend renders a simulated shell that
	// never leaves the browser.
	if settings.NodeSettings.Demo {
		cosy.ErrHandler(c, middleware.ErrDisabledInDemo)
		return
	}

	// A core that bundles the terminal module runs the shell through it. The
	// in-process PTY stays as the fallback for a source build without modules.
	if moduleio.EnsureTerminal(c.Request.Context()) == nil && serveLocalModulePty(c) {
		return
	}

	var upGrader = websocket.Upgrader{
		CheckOrigin: middleware.CheckWebSocketOrigin,
	}
	// upgrade http to websocket
	ws, err := upGrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return
	}

	defer ws.Close()

	p, err := pty.NewPipeLine(ws)
	if err != nil {
		logger.Error(err)
		return
	}

	defer p.Close()

	// Each pump reports exactly once. Stop its peer on the first completion,
	// then collect both results so a normal close cannot hide a real failure.
	errorChan := make(chan error, 2)
	go p.ReadPtyAndWriteWs(errorChan)
	go p.ReadWsAndWritePty(errorChan)

	err = <-errorChan
	p.Close()

	if err != nil {
		logger.Error(err)
	}
	if err = <-errorChan; err != nil {
		logger.Error(err)
	}
}

// serveLocalModulePty bridges a WebSocket to the terminal module. The module
// speaks JSON lines on stdin and raw PTY bytes on stdout, exactly like it does
// on a headless node.
func serveLocalModulePty(c *gin.Context) bool {
	upgrader := websocket.Upgrader{CheckOrigin: middleware.CheckWebSocketOrigin}
	ws, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return true
	}
	defer ws.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin, stdinWriter := io.Pipe()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			_, message, readErr := ws.ReadMessage()
			if readErr != nil {
				cancel()
				_ = stdinWriter.Close()
				return
			}
			if _, writeErr := stdinWriter.Write(append(message, '\n')); writeErr != nil {
				cancel()
				return
			}
		}
	}()

	runErr := moduleio.RunTerminal(ctx, stdin, moduleSocketWriter{ws: ws})
	cancel()
	_ = stdin.Close()
	_ = stdinWriter.Close()
	<-readDone
	if runErr != nil && ctx.Err() == nil {
		logger.Error(runErr)
	}
	return true
}

type moduleSocketWriter struct{ ws *websocket.Conn }

func (w moduleSocketWriter) Write(p []byte) (int, error) {
	_ = w.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := w.ws.WriteMessage(websocket.TextMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func proxyRuntimePty(c *gin.Context) {
	node, ok := nodecontext.Node(c)
	if !ok {
		c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
		return
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, "terminal-node"); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	base, err := url.Parse(node.URL)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/agent/v1/modules/ws"
	base.RawQuery = url.Values{"module": {"terminal-node"}}.Encode()
	if base.Scheme == "https" {
		base.Scheme = "wss"
	} else {
		base.Scheme = "ws"
	}
	proxy, err := websocketproxy.NewProxy(base.String(), func(r *http.Request) error {
		r.Header.Del("X-Node-ID")
		query := r.URL.Query()
		query.Del("x_node_id")
		query.Del("token")
		query.Set("module", "terminal-node")
		r.URL.RawQuery = query.Encode()
		return nodeauth.SignWebSocketHeaders(node, r.URL.String(), r.Header)
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	proxy.Proxy(c.Writer, c.Request)
}
