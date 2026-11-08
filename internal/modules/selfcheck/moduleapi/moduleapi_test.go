package moduleapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// TestInitSettingsFromEnv pins the one-shot settings load the artifact performs
// from NGINX_UI_CONFIG_PATH. A missing file is covered by prepareModule above.
func TestInitSettingsFromEnv(t *testing.T) {
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[nginx]\nConfigDir = /tmp/nginx-selfcheck-test\n"), 0o644))

	previousNginx := *settings.NginxSettings
	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() {
		*settings.NginxSettings = previousNginx
		cSettings.ConfPath = previousConfPath
	})
	t.Setenv(ConfigPathEnv, confPath)

	initSettingsFromEnv()
	require.Equal(t, "/tmp/nginx-selfcheck-test", settings.NginxSettings.ConfigDir)
	require.Equal(t, confPath, cSettings.ConfPath)
}

// prepareModule mirrors the artifact startup. A missing configuration file is
// the documented fallback: the task list is still built and the checks report
// against the zero-value settings.
func prepareModule(t *testing.T) *Server {
	t.Helper()
	t.Setenv(ConfigPathEnv, filepath.Join(t.TempDir(), "missing.ini"))
	Prepare()
	return New()
}

func TestServeSelfCheckReport(t *testing.T) {
	server := prepareModule(t)
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: SelfCheckPath})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.Equal(t, JSONContentType, response.ContentType)

	var reports []map[string]any
	require.NoError(t, json.Unmarshal(response.Body, &reports), string(response.Body))
	require.NotEmpty(t, reports)
	for _, report := range reports {
		require.Contains(t, report, "key")
		require.Contains(t, report, "name")
		require.Contains(t, report, "status")
	}
}

func TestServeTimeout(t *testing.T) {
	server := prepareModule(t)
	server.timeoutDelay = 5 * time.Millisecond
	response := server.Serve(context.Background(), Params{Method: http.MethodGet, Path: TimeoutPath})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.JSONEq(t, `{"message":"ok"}`, string(response.Body))
}

func TestServeTimeoutHonoursContextCancellation(t *testing.T) {
	server := prepareModule(t)
	server.timeoutDelay = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	response := server.Serve(ctx, Params{Method: http.MethodGet, Path: TimeoutPath})
	require.Equal(t, http.StatusInternalServerError, response.Status, string(response.Body))
}

func TestServeFixUnknownTaskKeepsCosyError(t *testing.T) {
	server := prepareModule(t)
	response := server.Serve(context.Background(), Params{
		Method: http.MethodPost, Path: FixPathPrefix + "missing-task" + FixPathSuffix,
	})
	require.Equal(t, http.StatusInternalServerError, response.Status, string(response.Body))
	var payload struct {
		Scope string `json:"scope"`
		Code  int32  `json:"code"`
	}
	require.NoError(t, json.Unmarshal(response.Body, &payload), string(response.Body))
	require.Equal(t, "self_check", payload.Scope)
	require.Equal(t, int32(40400), payload.Code)
}

func TestServeUnknownPath(t *testing.T) {
	server := prepareModule(t)
	for _, params := range []Params{
		{Method: http.MethodGet, Path: "/api/self_check/unknown"},
		{Method: http.MethodPost, Path: SelfCheckPath},
		{Method: http.MethodPost, Path: FixPathPrefix + FixPathSuffix},
	} {
		response := server.Serve(context.Background(), params)
		require.Equal(t, http.StatusNotFound, response.Status, string(response.Body))
	}
}

func TestServeWebSocketProbe(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, ServeWebSocket(bytes.NewBuffer(nil), &out))
	require.JSONEq(t, `{"message":"ok"}`, out.String())
}
