// Package moduleapi implements the upgrade discovery HTTP API for the upgrade
// controller artifact.
//
// The artifact serves release metadata, the running version and the upgrade
// channel. The actual upgrade execution stays in the core
// (internal/modules/upgrade.PerformCoreUpgrade) because it runs
// internal/upgrader and restarts the core process through risefront.
//
// The channel lives in the core configuration file, so the artifact reads and
// writes the same app.ini the core uses. The installer exports its path as
// NGINX_UI_CONFIG_PATH; a missing path is reported as an unavailable endpoint
// instead of crashing the worker.
package moduleapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/uozi-tech/cosy"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// ConfigPathEnv carries the core app.ini path to the artifact. The installer
// sets it from settings.ConfPath.
const ConfigPathEnv = "NGINX_UI_CONFIG_PATH"

// Version detail exported by the installer. The artifact is built separately
// from the core, so it cannot read the core's build metadata by itself.
const (
	InstanceIDEnv = "NGINX_UI_UPGRADE_INSTANCE_ID"
	VersionEnv    = "NGINX_UI_UPGRADE_VERSION"
	BuildIDEnv    = "NGINX_UI_UPGRADE_BUILD_ID"
	TotalBuildEnv = "NGINX_UI_UPGRADE_TOTAL_BUILD"
	ShortHashEnv  = "NGINX_UI_UPGRADE_SHORT_HASH"
)

// JSONContentType matches the content type the builtin Gin handlers produced.
const JSONContentType = "application/json; charset=utf-8"

const (
	defaultUpgradeChannel = "stable"
	notFoundPathMessage   = "not found"
)

// Params is the HTTP action payload the core dispatches to the artifact.
type Params struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Body   string `json:"body"`
	// Legacy reports that the request came through a claimed legacy prefix.
	Legacy bool `json:"legacy"`
	// ReadOnlyToken reports a service token without write scope. The upgrade
	// discovery API never returns secrets, so it has no redaction to apply.
	ReadOnlyToken bool `json:"read_only_token"`
}

// Response is one HTTP result. The artifact worker turns it into the typed
// response envelope the core understands.
type Response struct {
	Status      int
	ContentType string
	Headers     map[string]string
	Body        []byte
}

// Server answers upgrade discovery actions. The release and runtime lookups
// are fields so a test can replace them without reaching the network.
type Server struct {
	configPath  string
	release     func(channel string) (version.TRelease, error)
	runtimeInfo func() (version.RuntimeInfo, error)
	settingsMu  sync.Mutex
}

// New returns a server that reads the configuration at configPath.
func New(configPath string) *Server {
	return &Server{
		configPath:  configPath,
		release:     version.GetRelease,
		runtimeInfo: version.GetRuntimeInfo,
	}
}

// NewFromEnv builds the server from NGINX_UI_CONFIG_PATH and initializes the
// core settings the channel endpoint persists. A missing or unreadable path
// is returned as an error so the artifact answers 503 instead of panicking in
// settings.Init.
func NewFromEnv() (*Server, error) {
	path := strings.TrimSpace(os.Getenv(ConfigPathEnv))
	if path == "" {
		return nil, fmt.Errorf("%s is not set", ConfigPathEnv)
	}
	server := New(path)
	if err := server.reloadSettings(); err != nil {
		return nil, err
	}
	return server, nil
}

// Serve routes one HTTP action. Unknown paths answer 404 so a misrouted
// request never looks successful.
func (s *Server) Serve(params Params) Response {
	method := strings.ToUpper(params.Method)
	path := strings.TrimSuffix(params.Path, "/")
	values, err := url.ParseQuery(params.Query)
	if err != nil {
		values = url.Values{}
	}

	switch {
	case method == http.MethodGet && path == "/api/upgrade/release":
		return s.releaseResponse(values.Get("channel"))
	case method == http.MethodGet && path == "/api/upgrade/current":
		return s.currentVersionResponse()
	case method == http.MethodGet && path == "/api/upgrade/channel":
		return s.channelResponse()
	case method == http.MethodPost && path == "/api/upgrade/channel":
		return s.saveChannelResponse(params.Body)
	default:
		return notFoundResponse()
	}
}

// reloadSettings re-reads the core configuration before a request that reads
// or writes settings. Worker processes outlive one request, so a value saved
// by another worker must be visible here without restarting this process.
func (s *Server) reloadSettings() error {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()

	info, err := os.Stat(s.configPath)
	if err != nil {
		return fmt.Errorf("upgrade module config %q: %w", s.configPath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("upgrade module config %q is a directory", s.configPath)
	}
	settings.Init(s.configPath)
	return nil
}

func (s *Server) releaseResponse(channel string) Response {
	// Re-read the configuration so a proxy change made in the settings center
	// applies to the next lookup instead of waiting for a worker restart.
	if err := s.reloadSettings(); err != nil {
		return unavailableResponse(err)
	}
	data, err := s.release(channel)
	if err != nil {
		return errorResponse(err)
	}
	runtimeInfo, err := s.runtimeInfo()
	if err != nil {
		return errorResponse(err)
	}
	type releasePayload struct {
		version.TRelease
		version.RuntimeInfo
	}
	return jsonResponse(http.StatusOK, releasePayload{data, runtimeInfo})
}

type currentVersionPayload struct {
	*version.Info
	InstanceID string `json:"instance_id"`
}

func (s *Server) currentVersionResponse() Response {
	response := jsonResponse(http.StatusOK, currentVersionPayload{
		Info:       currentVersionInfo(),
		InstanceID: os.Getenv(InstanceIDEnv),
	})
	response.Headers = map[string]string{"Cache-Control": "no-store"}
	return response
}

// currentVersionInfo applies the build metadata the installer exported. The
// fallback keeps a hand-installed artifact reporting its own build.
func currentVersionInfo() *version.Info {
	info := *version.GetVersionInfo()
	info.Version = envString(VersionEnv, info.Version)
	info.BuildId = envInt(BuildIDEnv, info.BuildId)
	info.TotalBuild = envInt(TotalBuildEnv, info.TotalBuild)
	info.ShortHash = envString(ShortHashEnv, info.ShortHash)
	return &info
}

func envString(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func envInt(key string, fallback int) int {
	value, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return fallback
	}
	return parsed
}

func (s *Server) channelResponse() Response {
	if err := s.reloadSettings(); err != nil {
		return unavailableResponse(err)
	}
	return jsonResponse(http.StatusOK, map[string]any{
		"channel": normalizeUpgradeChannel(settings.NodeSettings.UpgradeChannel),
	})
}

type upgradeChannelPayload struct {
	Channel string `json:"channel"`
}

func (s *Server) saveChannelResponse(body string) Response {
	payload, invalid := decodeChannelPayload(body)
	if invalid != nil {
		return *invalid
	}
	if err := s.reloadSettings(); err != nil {
		return unavailableResponse(err)
	}
	if err := settings.Update(func() {
		settings.NodeSettings.UpgradeChannel = payload.Channel
	}); err != nil {
		return errorResponse(err)
	}
	return jsonResponse(http.StatusOK, map[string]any{"channel": payload.Channel})
}

// decodeChannelPayload reproduces the cosy BindAndValid contract the builtin
// handler used: malformed JSON and an unknown channel answer 406 with the
// validate error shape.
func decodeChannelPayload(body string) (upgradeChannelPayload, *Response) {
	var payload upgradeChannelPayload
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		response := validateErrorResponse(map[string]any{"body": err.Error()})
		return payload, &response
	}
	switch payload.Channel {
	case "stable", "prerelease", "dev":
		return payload, nil
	case "":
		response := validateErrorResponse(map[string]any{
			"channel": "Channel is a required field",
		})
		return payload, &response
	default:
		response := validateErrorResponse(map[string]any{
			"channel": "Channel must be one of [stable prerelease dev]",
		})
		return payload, &response
	}
}

func normalizeUpgradeChannel(channel string) string {
	switch channel {
	case "stable", "prerelease", "dev":
		return channel
	default:
		return defaultUpgradeChannel
	}
}

func validateErrorResponse(errorsMap map[string]any) Response {
	return jsonResponse(http.StatusNotAcceptable, map[string]any{
		"scope":   "validate",
		"code":    http.StatusNotAcceptable,
		"message": "Requested with wrong parameters",
		"errors":  errorsMap,
	})
}

// errorResponse mirrors cosy.ErrHandler: a cosy error keeps its scope and
// numeric code, every other error answers a 500 with the message in
// non-release mode.
func errorResponse(err error) Response {
	var cosyErr *cosy.Error
	if errors.As(err, &cosyErr) {
		return jsonResponse(http.StatusInternalServerError, cosyErr)
	}
	message := err.Error()
	if cSettings.ServerSettings.RunMode == "release" {
		message = "Server Error"
	}
	return jsonResponse(http.StatusInternalServerError, map[string]any{
		"code":    http.StatusInternalServerError,
		"message": message,
	})
}

func unavailableResponse(err error) Response {
	return jsonResponse(http.StatusServiceUnavailable, map[string]any{
		"code":    http.StatusServiceUnavailable,
		"message": "upgrade module configuration is unavailable: " + err.Error(),
	})
}

func notFoundResponse() Response {
	return jsonResponse(http.StatusNotFound, map[string]any{
		"code":    http.StatusNotFound,
		"message": notFoundPathMessage,
	})
}

func jsonResponse(status int, payload any) Response {
	body, err := json.Marshal(payload)
	if err != nil {
		return Response{
			Status:      http.StatusInternalServerError,
			ContentType: JSONContentType,
			Body:        []byte(`{"code":500,"message":"failed to encode response"}`),
		}
	}
	return Response{Status: status, ContentType: JSONContentType, Body: body}
}
