// Command nginx-nginx-management-module serves the nginx management HTTP API
// as an external controller module. It runs the handlers
// internal/modules/nginxmanagement keeps for the runtime-node fallback in the
// artifact process, against the same app.ini and SQLite database the core uses.
//
// The site navigation, HTTPS onboarding and upstream availability WebSockets
// stay core-owned: they expose in-memory state a module process cannot own.
// The core also keeps the stateful site-navigation and upstream availability
// reads, the ingress apply queue and the public maintenance pages. The runtime
// (minimal-agent) node fallback stays in the core because a minimal agent
// cannot host a controller artifact.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/moduleworker"
	"github.com/uozi-tech/cosy/logger"
)

var moduleServer = moduleworker.Lazy(moduleapi.NewFromEnv)

func main() {
	moduleworker.Run(moduleworker.Options{
		Base64:         true,
		RedirectStdout: true,
		Init:           func() { logger.Init("release") },
		BufferSize:     32 << 20,
		ErrorResponse:  moduleapi.ErrorResponse,
	}, func(ctx context.Context, params modulekit.Params) modulekit.Response {
		module, err := moduleServer()
		if err != nil {
			return moduleapi.ErrorResponse(503, "nginx-management module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
