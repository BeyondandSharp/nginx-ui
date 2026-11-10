// Command nginx-dns-controller-module serves the DNS domain, record and DDNS
// management HTTP API as an external controller module. It runs the handlers
// internal/modules/dns keeps for the runtime-node fallback in the artifact
// process, against the same app.ini and SQLite database the core uses.
//
// The DNS-01 challenge actions (/api/dns/challenge/*) stay core-owned: they
// dispatch to the runtime dns-node executor, which a controller artifact cannot
// host. The runtime-node fallback and the core DNS domain storage provider
// bootstrap also stay in the core for the same reason.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/dns/moduleapi"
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
			return moduleapi.ErrorResponse(503, "dns module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
