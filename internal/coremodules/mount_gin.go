//go:build !agent

package coremodules

import (
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
)

// MountPoints are the router groups a builtin module may attach to. They mirror
// the three authorization levels of the core API, so a capability moves into a
// module without changing its public paths or its guards.
type MountPoints struct {
	// Public is reachable before sign-in. Use it only for sign-in, callbacks
	// and capability discovery.
	Public *gin.RouterGroup
	// Local is authenticated and controller-local: it never proxies to a
	// selected remote node. Use it for account and controller state.
	Local *gin.RouterGroup
	// Proxy is authenticated and proxy-aware. This is where a capability page
	// mounts, because it may target the selected node.
	Proxy *gin.RouterGroup
	// WebSocket is the authenticated WebSocket group. Use it for a duplex or
	// server-push endpoint a capability owns.
	WebSocket *gin.RouterGroup
	// Setup is the first-run setup group. Use it only for routes that must be
	// reachable before the instance is configured.
	Setup *gin.RouterGroup
	// LocalWebSocket is authenticated but never proxied to a remote node. Use
	// it for controller-local streams.
	LocalWebSocket *gin.RouterGroup
	// Root is the engine root, for public routes that do not live under /api,
	// such as the maintenance page served to site visitors.
	Root *gin.RouterGroup
}

// BuiltinRouter is a builtin module that owns HTTP routes. Mount runs once at
// startup, and each group already carries the middleware of its level.
type BuiltinRouter interface {
	Builtin
	Mount(points MountPoints)
}

// MountBuiltins mounts the HTTP routes of every registered builtin module. Each
// group must already carry the middleware of its level; the host adds an
// availability gate so disabling or uninstalling a builtin stops serving it.
func (h *Host) MountBuiltins(points MountPoints) {
	h.mu.Lock()
	names := make([]string, 0, len(h.builtins))
	for name := range h.builtins {
		names = append(names, name)
	}
	h.mu.Unlock()
	slices.Sort(names)
	for _, name := range names {
		h.mu.Lock()
		item := h.builtins[name]
		h.mu.Unlock()
		router, ok := item.(BuiltinRouter)
		if !ok {
			continue
		}
		router.Mount(MountPoints{
			Public:         h.gate(points.Public, name),
			Local:          h.gate(points.Local, name),
			Proxy:          h.gate(points.Proxy, name),
			WebSocket:      h.gate(points.WebSocket, name),
			Setup:          h.gate(points.Setup, name),
			LocalWebSocket: h.gate(points.LocalWebSocket, name),
			Root:           h.gate(points.Root, name),
		})
	}
}

// gate wraps a router group with the availability check of one builtin module.
// A nil group stays nil, so a module can tell which levels the caller exposes.
func (h *Host) gate(r *gin.RouterGroup, name string) *gin.RouterGroup {
	if r == nil {
		return nil
	}
	return r.Group("", func(c *gin.Context) {
		if !h.BuiltinAvailable(name) {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"message": "module is not available"})
			return
		}
		c.Next()
	})
}
