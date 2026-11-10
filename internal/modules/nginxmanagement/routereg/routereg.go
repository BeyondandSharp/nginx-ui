// Package routereg holds the declarative HTTP route table shape shared by the
// nginx-management handler packages. Each handler package lists its routes once
// and registers them in four places:
//
//   - the package InitRouter (used by router tests and the route-gate audits),
//     with the caller gates the builtin applied;
//   - the core router, which keeps the same gates and adds the artifact
//     dispatch wrapper so a local full node is served by the artifact while a
//     runtime node keeps the core handler;
//   - the controller artifact, which registers the handlers without gates
//     because the core has already applied them before dispatch;
//   - the node module, which serves the node-owned record and file routes from
//     the node database. It skips CoreOwned routes and the NodeExcluded routes
//     whose authority stays controller-side.
//
// Keeping one table means a route can never gain or lose its gate in one place
// only. Routes marked CoreOwned stay in the core process: their state is
// in-memory (site navigation, upstream availability) or their work is executed
// by a core worker (the ingress apply queue). Routes marked NodeExcluded stay
// controller-side in the node module: they issue or import certificates, which
// the node module must never own in this phase.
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
	// NodeExcluded marks a route the node module must not mount even though
	// the controller artifact serves it. Certificate issuance, HTTPS
	// onboarding and certificate import stay controller-side until the
	// cert-store node ownership lands.
	NodeExcluded bool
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
	register(r, routes, registration{gates: true, dispatch: dispatch})
}

// RegisterArtifact registers the routes the controller artifact serves. It
// skips CoreOwned routes and adds no gates: the core router runs them before it
// dispatches the request, so a second copy in the artifact would need the
// security state the worker does not carry.
func RegisterArtifact(r gin.IRoutes, routes []Route) {
	register(r, routes, registration{artifact: true})
}

// RegisterNode registers the routes the node module serves. It skips CoreOwned
// routes, like the controller artifact, and NodeExcluded routes, whose
// authority stays controller-side. It adds no gates for the same reason as
// RegisterArtifact.
func RegisterNode(r gin.IRoutes, routes []Route) {
	register(r, routes, registration{artifact: true, node: true})
}

// registration selects which parts of a route table a caller mounts.
type registration struct {
	// artifact skips CoreOwned routes.
	artifact bool
	// node skips NodeExcluded routes in addition to CoreOwned routes.
	node bool
	// gates adds the builtin caller gates.
	gates bool
	// dispatch wraps the handlers the artifact or node serves.
	dispatch func(gin.HandlerFunc) gin.HandlerFunc
}

func register(r gin.IRoutes, routes []Route, options registration) {
	for _, route := range routes {
		if options.artifact && route.CoreOwned {
			continue
		}
		if options.node && route.NodeExcluded {
			continue
		}
		handler := route.Handler
		if !route.CoreOwned && options.dispatch != nil {
			handler = options.dispatch(handler)
		}
		handlers := make([]gin.HandlerFunc, 0, 3)
		if options.gates {
			handlers = append(handlers, CoreGates(route)...)
		}
		handlers = append(handlers, handler)
		r.Handle(route.Method, route.Path, handlers...)
	}
}
