// Package testmessage keeps the external notification test delivery in the
// core. The notify API and channel configuration moved into a controller
// artifact, but sending a test message is delivery: it must run in the core
// even when the artifact is not installed, so the route stays core-owned and
// never reaches the module dispatcher.
package testmessage

import (
	"context"
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
)

const testTimeout = 10 * time.Second

// InitRouter registers the core-owned test route with the same interactive,
// secure-session and demo guards the builtin module applied.
func InitRouter(r *gin.RouterGroup) {
	r.POST(
		"/external_notifies/test",
		middleware.RequireInteractiveUser(),
		middleware.RequireSecureSession(),
		middleware.RejectInDemo(),
		TestMessage,
	)
}

// TestMessage sends a test message with direct parameters.
func TestMessage(c *gin.Context) {
	var req struct {
		Type     string            `json:"type" binding:"required"`
		Language string            `json:"language" binding:"required"`
		Config   map[string]string `json:"config" binding:"required"`
	}
	if !cosy.BindAndValid(c, &req) {
		return
	}

	// Send the test notification with the direct parameters the caller
	// supplied; no stored channel is read or written.
	ctx, cancel := context.WithTimeout(c.Request.Context(), testTimeout)
	defer cancel()

	if err := notification.SendTestMessageContext(ctx, req.Type, req.Language, req.Config); err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}
