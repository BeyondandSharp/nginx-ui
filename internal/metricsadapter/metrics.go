package metricsadapter

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	wsutil "github.com/0xJacky/Nginx-UI/internal/websocket"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy/logger"
)

const ModuleName = "metrics-history"

// Init returns the latest node metrics sample.
func Init(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ctx := c.Request.Context()
	if err := nodemodule.Ensure(ctx, node, client, ModuleName); err != nil {
		c.JSON(http.StatusConflict, gin.H{"message": "metrics-history module is not available: " + err.Error()})
		return
	}
	raw, err := nodemodule.Run(ctx, node, client, ModuleName, "metrics.init", nil)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// Stream relays node samples to the analytics WebSocket.
func Stream(c *gin.Context) {
	stream(c, time.Second)
}

// Intro relays node samples to the intro WebSocket.
func Intro(c *gin.Context) {
	stream(c, 10*time.Second)
}

func stream(c *gin.Context, interval time.Duration) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ctx := c.Request.Context()
	if err := nodemodule.Ensure(ctx, node, client, ModuleName); err != nil {
		c.JSON(http.StatusConflict, gin.H{"message": "metrics-history module is not available: " + err.Error()})
		return
	}
	ws, err := wsutil.Upgrade(c)
	if err != nil {
		return
	}
	defer ws.Close()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		raw, runErr := nodemodule.Run(ctx, node, client, ModuleName, "metrics.sample", nil)
		if runErr != nil {
			logger.Error(runErr)
			return
		}
		if !json.Valid(raw) {
			return
		}
		if err := ws.WriteMessage(websocket.TextMessage, raw); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
