// Command nginx-users-ext-module serves the public OIDC and CASdoor sign-in
// routes as an external controller module. It runs the handlers
// internal/modules/usersext keeps in the artifact process, against the same
// app.ini and SQLite database the core and the built-in users-base module use.
//
// The artifact owns the whole external identity surface: the core registers the
// five public routes explicitly and dispatches them here, and answers 404 when
// the artifact is missing or disabled. There is no in-process fallback handler.
// The routes stay controller-local: a browser login callback belongs to the
// controller that issued the state cookie, so selecting a runtime node never
// tunnels it.
package main

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/usersext/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/moduleworker"
	"github.com/uozi-tech/cosy/logger"
)

var moduleServer = moduleworker.Lazy(moduleapi.NewFromEnv)

func main() {
	moduleworker.Run[moduleapi.Params](moduleworker.Options{
		Base64:         true,
		RedirectStdout: true,
		BufferSize:     16 << 20,
		Init:           func() { logger.Init("release") },
		ErrorResponse:  moduleapi.ErrorResponse,
	}, func(ctx context.Context, params moduleapi.Params) modulekit.Response {
		module, err := moduleServer()
		if err != nil {
			return moduleapi.ErrorResponse(503, "users-ext module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
