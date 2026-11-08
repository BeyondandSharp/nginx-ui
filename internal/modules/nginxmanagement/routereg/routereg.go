// Package routereg holds the declarative HTTP route table shape shared by the
// nginx-management handler packages. Each handler package lists its routes once
// and registers them in three places:
//
//   - the package InitRouter (used by router tests and the route-gate audits),
//     with the caller gates the builtin applied;
//   - the core router, which keeps the same gates and adds the artifact
//     dispatch wrapper so a local full node is served by the artifact while a
//     runtime node keeps the core handler;
//   - the controller artifact, which registers the handlers without gates
//     because the core has already applied them before dispatch.
//
// Keeping one table means a route can never gain or lose its gate in one place
// only. Routes marked CoreOwned stay in the core process: their state is
// in-memory (site navigation, upstream availability) or their work is executed
// by a core worker (the ingress apply queue). The artifact registration skips
// them.
package routereg

import (
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

// Route is one HTTP route of the nginx-management management surface.
type Route struct {
	Method  string
	Path    string
	Handler gin.HandlerFunc
	// Secure marks a mutation that required a verified secure session as a
	// builtin route.
	Secure bool
	// Demo marks a route the builtin refused in demo mode.
	Demo bool
	// CoreOwned marks a route that stays in the core process because it reads
	// core in-memory state or depends on a core background worker.
	CoreOwned bool
}

// CoreGates returns the caller gates in the order the builtin registered them:
// the group-level secure-session check first, then the route-level demo
// refusal.
func CoreGates(route Route) []gin.HandlerFunc {
	gates := make([]gin.HandlerFunc, 0, 2)
	if route.Secure {
		gates = append(gates, middleware.RequireSecureSession())
	}
	if route.Demo {
		gates = append(gates, middleware.RejectInDemo())
	}
	return gates
}

// RegisterCore registers every route of the table with the builtin gates. A
// dispatch wrapper is applied to the routes the artifact serves; a CoreOwned
// route always keeps its core handler. A nil dispatch registers the core
// handlers only, which is what the package InitRouter tests use.
func RegisterCore(r gin.IRoutes, routes []Route, dispatch func(gin.HandlerFunc) gin.HandlerFunc) {
	register(r, routes, true, false, dispatch)
}

// RegisterArtifact registers the routes the controller artifact serves. It
// skips CoreOwned routes and adds no gates: the core router runs them before it
// dispatches the request, so a second copy in the artifact would need the
// security state the worker does not carry.
func RegisterArtifact(r gin.IRoutes, routes []Route) {
	register(r, routes, false, true, nil)
}

func register(r gin.IRoutes, routes []Route, gates, artifact bool,
	dispatch func(gin.HandlerFunc) gin.HandlerFunc,
) {
	for _, route := range routes {
		if artifact && route.CoreOwned {
			continue
		}
		handler := route.Handler
		if !route.CoreOwned && dispatch != nil {
			handler = dispatch(handler)
		}
		handlers := make([]gin.HandlerFunc, 0, 3)
		if gates {
			handlers = append(handlers, CoreGates(route)...)
		}
		handlers = append(handlers, handler)
		r.Handle(route.Method, route.Path, handlers...)
	}
}
