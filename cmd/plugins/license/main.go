// Command nginx-license-module serves the license inventory as an external controller module.
package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/license"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/moduleworker"
)

func main() {
	moduleworker.Run[modulekit.Params](moduleworker.Options{
		BufferSize: 8 << 20,
	}, func(_ context.Context, params modulekit.Params) modulekit.Response {
		payload, err := handlePath(params.Path)
		if err != nil {
			return modulekit.JSONResponse(500, map[string]string{"message": err.Error()})
		}
		return modulekit.JSONResponse(200, payload)
	})
}

func handlePath(path string) (any, error) {
	switch strings.TrimSuffix(path, "/") {
	case "/api/licenses":
		return license.GetLicenseInfo()
	case "/api/licenses/backend":
		return license.GetBackendLicenses()
	case "/api/licenses/frontend":
		return license.GetFrontendLicenses()
	case "/api/licenses/stats":
		return license.GetLicenseStats()
	}
	return nil, fmt.Errorf("unknown path %q", path)
}
