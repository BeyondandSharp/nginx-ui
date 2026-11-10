// Command nginx-host-mode-module serves the host setup wizard HTTP API as an
// external controller module. It runs the handlers internal/modules/hostmode
// keeps for the core fallback in the artifact process, against the same app.ini
// the core uses.
//
// The SSH transport (internal/host/ssh), the setup rendering/verification
// service (internal/host/setup), the nginx host runner state and the host
// settings fields stay in the core: the wizard snapshots and the nginx control
// path both use them, and the settings module owns the values the wizard
// finally saves. The artifact never opens the controller database; it needs
// only the configuration file, so the worker is CGO-free.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/hostmode/moduleapi"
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
			return moduleapi.ErrorResponse(503, "host-mode module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
