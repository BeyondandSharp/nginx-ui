// Package moduleapiserver holds the Gin, GORM and settings helpers shared by
// the controller artifacts that run the core handlers in their own process.
package moduleapiserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// ConfigPathEnv carries the core configuration path into the artifact.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

// ReadOnlyTokenHeader marks a reconstructed request made with a read-only
// service token.
const ReadOnlyTokenHeader = "X-Nginx-UI-Module-Read-Only"

// UserHeader carries the authenticated caller to the artifact handlers.
const UserHeader = "X-Nginx-UI-Module-User"

// VerifiedTwoFactorHeader restores the secure-session marker the host-mode
// handlers read.
const VerifiedTwoFactorHeader = "X-Nginx-UI-Module-Verified-Two-Factor"

// Params is the HTTP action payload the core dispatches to an artifact.
type Params = modulekit.Params

// Response is one HTTP result.
type Response = modulekit.Response

// ErrorResponse renders the cosy-shaped error the in-core handlers returned.
func ErrorResponse(status int, message string) Response {
	body, err := json.Marshal(map[string]string{"message": message})
	if err != nil {
		body = []byte(`{"message":"module error"}`)
	}
	return Response{Status: status, ContentType: modulekit.JSONContentType, Body: body}
}

// CoreDatabasePath mirrors how the kernel resolves the database file: the
// directory of app.ini plus the configured database name.
func CoreDatabasePath() (string, error) {
	name := strings.TrimSpace(settings.DatabaseSettings.GetName())
	if name == "" {
		return "", errors.New("database name is empty")
	}
	configPath := cSettings.ConfPath
	if strings.TrimSpace(configPath) == "" {
		return "", errors.New("core configuration path is empty")
	}
	return filepath.Join(filepath.Dir(configPath), name+".db"), nil
}

// ReadOnlyTokenContext restores the service-token rule the core forwards as
// action data, so handlers can keep hiding stored secrets.
func ReadOnlyTokenContext(moduleName string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader(ReadOnlyTokenHeader) == "1" {
			c.Set(mcp.ServiceTokenPrincipalKey, &mcp.ServiceTokenPrincipal{
				Name: moduleName, Scopes: []string{model.APITokenScopeRead},
			})
		}
		c.Next()
	}
}

// Serve routes one HTTP action through the private Gin engine.
func Serve(engine *gin.Engine, ctx context.Context, params Params) Response {
	method := strings.ToUpper(strings.TrimSpace(params.Method))
	path := params.Path
	if method == "" || path == "" {
		return modulekit.ErrorResponse(http.StatusBadRequest, "missing method or path")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	target := path
	if params.Query != "" {
		target += "?" + params.Query
	}
	request := httptest.NewRequest(method, target, strings.NewReader(params.Body))
	request = request.WithContext(ctx)
	if params.Body != "" {
		request.Header.Set("Content-Type", modulekit.JSONContentType)
	}
	if params.ReadOnlyToken {
		request.Header.Set(ReadOnlyTokenHeader, "1")
	}
	if params.User != 0 {
		request.Header.Set(UserHeader, strconv.FormatUint(params.User, 10))
	}
	if params.VerifiedTwoFactor {
		request.Header.Set(VerifiedTwoFactorHeader, "1")
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return modulekit.ResponseFromRecorder(recorder)
}
