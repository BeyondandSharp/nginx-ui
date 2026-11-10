// Command nginx-acme-controller-module serves the ACME management HTTP API as
// an external controller module. It runs the handlers internal/modules/acme
// keeps for the runtime-node fallback in the artifact process, against the same
// app.ini and SQLite database the core uses.
//
// Certificate issuance (the /api/domain/:name/cert WebSocket) stays core-owned:
// it talks to a real ACME CA and a minimal agent cannot host a controller
// artifact. The runtime-node fallback also stays in the core for the same
// reason.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/acme/moduleapi"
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
			return moduleapi.ErrorResponse(503, "acme module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
