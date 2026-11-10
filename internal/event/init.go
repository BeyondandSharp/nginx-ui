package event

import (
	"context"
)

// InitEventSystem initializes the event system
func InitEventSystem(ctx context.Context) {
	logInfo("Initializing event system...")

	// Initialize the event bus by getting the singleton instance
	GetEventBus()

	logInfo("Event system initialized successfully")
	defer ShutdownEventSystem()

	<-ctx.Done()
}

// ShutdownEventSystem gracefully shuts down the event system
func ShutdownEventSystem() {
	logInfo("Shutting down event system...")
	GetEventBus().Shutdown()
	logInfo("Event system shutdown completed")
}
