package system

import (
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/self_check"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

func SelfCheck(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		client, err := nodecontext.Agent(c)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		node, ok := nodecontext.Node(c)
		if !ok {
			c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
			return
		}
		if _, err := agentmodules.EnsureSelfCheck(c.Request.Context(), node, client); err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		raw, err := agentmodules.RunSelfCheckAction(c.Request.Context(), client)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
		return
	}
	if raw, err := plugins.RunLocalSelfCheck(c.Request.Context()); err == nil {
		c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
		return
	}
	report := self_check.Run()
	c.JSON(http.StatusOK, report)
}

func SelfCheckFix(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		c.JSON(http.StatusNotImplemented, gin.H{"message": "runtime self-check tasks are not auto-fixable"})
		return
	}
	if err := self_check.AttemptFix(c.Param("name")); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func CheckWebSocket(c *gin.Context) {
	var upgrader = websocket.Upgrader{
		CheckOrigin: middleware.CheckWebSocketOrigin,
	}
	ws, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return
	}
	defer ws.Close()
	err = ws.WriteJSON(gin.H{
		"message": "ok",
	})
	if err != nil {
		logger.Error(err)
		return
	}

	// Wait for the client to close after receiving the probe.
	// Closing immediately after writing creates a race: the connection may be
	// torn down before the browser has processed the open/message events.
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, _, err := ws.ReadMessage()
		if err != nil {
			break
		}
	}
}

func TimeoutCheck(c *gin.Context) {
	time.Sleep(time.Minute)
	c.JSON(http.StatusOK, gin.H{
		"message": "ok",
	})
}
