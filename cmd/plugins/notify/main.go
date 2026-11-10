// Command nginx-notify-module serves the notify HTTP API as an external
// controller module. Notification delivery stays in the core; this artifact
// only reads and writes the notify/notifications and notify/channels
// collections through the storage gateway.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/notify/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/moduleworker"
)

var moduleServer = moduleworker.Lazy(moduleapi.NewFromEnv)

func main() {
	moduleworker.Run(moduleworker.Options{
		Base64:        false,
		BufferSize:    8 << 20,
		ErrorResponse: modulekit.ErrorResponse,
	}, func(ctx context.Context, params modulekit.Params) modulekit.Response {
		module, err := moduleServer()
		if err != nil {
			return modulekit.ErrorResponse(503, "notify module storage is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
