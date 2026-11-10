// Command nginx-upgrade-module serves the upgrade discovery API as an external
// controller module.
//
// The artifact answers release metadata, the running version and the upgrade
// channel. The upgrade execution stays in the core: POST /api/upgrade/perform
// is a WebSocket route owned by router/routers.go because it runs
// internal/upgrader and restarts this process through risefront.
package main

import (
	"context"
	"encoding/json"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/modules/upgrade/moduleapi"
	"github.com/0xJacky/Nginx-UI/internal/moduleworker"
)

var moduleServer = moduleworker.Lazy(moduleapi.NewFromEnv)

func main() {
	moduleworker.Run(moduleworker.Options{
		BufferSize:    8 << 20,
		ErrorResponse: errorResponse,
	}, func(_ context.Context, params modulekit.Params) modulekit.Response {
		module, err := moduleServer()
		if err != nil {
			return errorResponse(503, "upgrade module is unavailable: "+err.Error())
		}
		return module.Serve(params)
	})
}

func errorResponse(status int, message string) modulekit.Response {
	body, _ := json.Marshal(map[string]any{"code": status, "message": message})
	return moduleapi.Response{
		Status:      status,
		ContentType: moduleapi.JSONContentType,
		Body:        body,
	}
}
