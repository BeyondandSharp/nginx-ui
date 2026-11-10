// Command nginx-audit-module serves the audit read API as an external
// controller module. Request recording, the JSONL audit file, rotation and
// retention stay in the core; this artifact only reads the read-only
// audit/events and audit/module-actions collections through the storage
// gateway.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/audit/moduleapi"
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
			return modulekit.ErrorResponse(503, "audit module storage is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
