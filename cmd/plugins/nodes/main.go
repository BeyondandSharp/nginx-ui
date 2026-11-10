// Command nginx-nodes-module serves the node and namespace management HTTP API
// as an external controller module. It runs the handlers
// internal/modules/nodes keeps in the artifact process, against the same
// app.ini and SQLite database the core uses.
//
// The enabled-node WebSocket (GET /api/nodes/enabled) stays core-owned: it reads
// the core's in-process analytic node map and must keep working when the
// artifact is disabled or removed. Node transport, request authentication and
// the credential crypto helpers also stay in the core and are linked here like
// any other library.
package main

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/nodes/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/moduleworker"
	"github.com/uozi-tech/cosy/logger"
)

var moduleServer = moduleworker.Lazy(moduleapi.NewFromEnv)

func main() {
	moduleworker.Run[moduleapi.Params](moduleworker.Options{
		Base64:         true,
		RedirectStdout: true,
		BufferSize:     32 << 20,
		Init:           func() { logger.Init("release") },
		ErrorResponse:  moduleapi.ErrorResponse,
	}, func(ctx context.Context, params moduleapi.Params) modulekit.Response {
		module, err := moduleServer()
		if err != nil {
			return moduleapi.ErrorResponse(503, "nodes module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
