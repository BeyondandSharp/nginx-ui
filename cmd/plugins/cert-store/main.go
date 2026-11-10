// Command nginx-cert-store-module serves the certificate store HTTP API as an
// external controller module. It runs the handlers internal/modules/certstore
// keeps for the runtime-node fallback in the artifact process, against the
// same app.ini and SQLite database the core uses.
//
// The revocation WebSocket stays core-owned: it talks to a real ACME CA and
// needs the caller gates the controller applies before the upgrade. The
// runtime (minimal-agent) node fallback also stays in the core because a
// minimal agent cannot host a controller artifact.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/moduleapi"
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
			return moduleapi.ErrorResponse(503, "cert-store module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
