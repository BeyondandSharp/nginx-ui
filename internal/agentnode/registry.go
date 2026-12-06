// Package agentnode implements the controller side of the standalone agent
// protocol.
//
// A standalone agent (cmd/agent) is a minimal process that exposes only the
// primitives the controller needs to read facts from the node and to push
// generated configuration to it. The controller keeps the selection of a node
// in the node proxy: after the proxy has authorized the caller, loaded the node
// and refused a disabled one, it puts the node in the Gin context and calls
// Dispatch. When the selected node is a standalone agent (protocol >= 2) and
// the route is registered here, the local handler answers the request instead
// of forwarding it.
//
// The package never imports api/*, so the API layer can depend on it without a
// cycle. The handlers themselves live in api/agentnode.
package agentnode

import (
	"sync"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

// NodeContextKey is the Gin context key under which the node proxy stores the
// loaded node before calling Dispatch.
const NodeContextKey = "agentnode.node"

// NodeIDContextKey is the Gin context key under which a dispatched request
// exposes the selected node id to middlewares that run after the handler, such
// as the audit logger. Proxy stores the loaded node itself under NodeContextKey,
// but an audit entry only needs the id.
const NodeIDContextKey = "agentnode.node_id"

// Key identifies a dispatchable route. Route is the Gin route path as reported
// by Context.FullPath, for example "/api/sites/:name"; method is upper case.
type Key struct {
	Method string
	Route  string
}

// Entry is one dispatch registration.
type Entry struct {
	// Capability is the agent primitive the handler needs. It is used by the
	// consistency tests and never decides whether a request is dispatched:
	// the UI capability mapping already hides routes whose primitive the node
	// does not report, and handlers can check the primitive themselves.
	Capability string
	Handler    gin.HandlerFunc
}

// Registration is a read-only snapshot of one registry entry, exported for the
// tests that keep the registry aligned with the routes the node proxy mounts.
type Registration struct {
	Method     string
	Route      string
	Capability string
}

var registry = struct {
	sync.RWMutex
	entries map[Key]Entry
}{entries: make(map[Key]Entry)}

// Register adds a route the controller handles locally when the selected node
// is a standalone agent. It is called by api/agentnode.Register before the
// proxied router groups are built; registering the same key again replaces the
// earlier handler.
func Register(method, route, capability string, handler gin.HandlerFunc) {
	if handler == nil {
		return
	}
	registry.Lock()
	defer registry.Unlock()
	registry.entries[Key{Method: method, Route: route}] = Entry{
		Capability: capability,
		Handler:    handler,
	}
}

// Registrations returns a snapshot of every registered route.
func Registrations() []Registration {
	registry.RLock()
	defer registry.RUnlock()
	out := make([]Registration, 0, len(registry.entries))
	for key, entry := range registry.entries {
		out = append(out, Registration{
			Method:     key.Method,
			Route:      key.Route,
			Capability: entry.Capability,
		})
	}
	return out
}

// Dispatch reports whether the request was handled locally. It is called by the
// node proxy after the caller has been authorized, the node loaded and a
// disabled node refused, so the checks it performs can only narrow the set of
// requests handled locally, never widen it.
//
// A request is dispatched only when its route is registered, the node is in the
// context and the node is a standalone agent. Every other request returns
// false and keeps being proxied exactly as before.
func Dispatch(c *gin.Context) bool {
	if c == nil {
		return false
	}
	route := c.FullPath()
	if route == "" {
		return false
	}

	registry.RLock()
	entry, ok := registry.entries[Key{Method: c.Request.Method, Route: route}]
	registry.RUnlock()
	if !ok {
		return false
	}

	node, ok := NodeFromContext(c)
	if !ok {
		return false
	}

	info, err := InfoFor(c, node)
	if err != nil || !IsStandaloneAgent(info) {
		return false
	}

	// The audit middleware reads this after the handler returns; it must be set
	// before the local handler runs so a dispatched request is attributed to
	// the node it acted on, not to the controller itself.
	c.Set(NodeIDContextKey, node.ID)
	entry.Handler(c)
	return true
}

// NodeFromContext returns the node the node proxy loaded for this request. It
// is only set right before Dispatch and therefore only readable from a
// dispatched handler.
func NodeFromContext(c *gin.Context) (*model.Node, bool) {
	if c == nil {
		return nil, false
	}
	value, ok := c.Get(NodeContextKey)
	if !ok {
		return nil, false
	}
	node, ok := value.(*model.Node)
	if !ok || node == nil {
		return nil, false
	}
	return node, true
}

// SelectedNodeID returns the id of the node the request is dispatched for, or 0
// when the request is handled for the local instance. It is a convenience for
// handlers that only need the id.
func SelectedNodeID(c *gin.Context) uint64 {
	node, ok := NodeFromContext(c)
	if !ok {
		return 0
	}
	return node.ID
}
