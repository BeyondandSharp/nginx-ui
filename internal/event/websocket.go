package event

import (
	"context"
)

// WebSocketHubManager manages WebSocket hub initialization and context handling
type WebSocketHubManager struct {
	ctx    context.Context
	cancel context.CancelFunc
}

var (
	wsHubManager *WebSocketHubManager
)

// InitWebSocketHub initializes the WebSocket hub with proper context handling
func InitWebSocketHub(ctx context.Context) {
	logInfo("Initializing WebSocket hub...")

	hubCtx, cancel := context.WithCancel(ctx)
	wsHubManager = &WebSocketHubManager{
		ctx:    hubCtx,
		cancel: cancel,
	}

	logInfo("WebSocket hub initialized successfully")

	// Wait for context cancellation
	go func() {
		<-hubCtx.Done()
		logInfo("WebSocket hub context cancelled")
	}()
}

// GetWebSocketContext returns the WebSocket hub context
func GetWebSocketContext() context.Context {
	if wsHubManager == nil {
		return context.Background()
	}
	return wsHubManager.ctx
}

// ShutdownWebSocketHub gracefully shuts down the WebSocket hub
func ShutdownWebSocketHub() {
	if wsHubManager != nil {
		wsHubManager.cancel()
		logInfo("WebSocket hub shutdown completed")
	}
}
