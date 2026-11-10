// Command nginx-backup-module serves the backup archive download and the
// auto-backup configuration HTTP API as an external controller module. It runs
// the handlers internal/modules/backup keeps for the runtime-node fallback in
// the artifact process, against the same app.ini and SQLite database the core
// uses.
//
// The backup archive service, the restore code and the auto-backup cron runner
// stay in the core. POST /api/restore and POST /api/setup/restore replace the
// application database and files and restart the process, so the artifact never
// mounts them. The archive download answers with ZIP bytes, so the worker
// envelope always base64-encodes the body.
package main

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/backup/moduleapi"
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
			return moduleapi.ErrorResponse(503, "backup module is unavailable: "+err.Error())
		}
		return module.Serve(ctx, params)
	})
}
