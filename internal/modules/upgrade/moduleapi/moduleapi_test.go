package moduleapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
)

func decodeResponse(t *testing.T, response Response) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body, &payload), string(response.Body))
	return payload
}

func TestCurrentVersionResponseUsesCoreMetadataAndIsNotCached(t *testing.T) {
	t.Setenv(InstanceIDEnv, "8c1f5a14-1111-4ddd-8aaa-0123456789ab")
	t.Setenv(VersionEnv, "v1.2.3")
	t.Setenv(BuildIDEnv, "42")
	t.Setenv(TotalBuildEnv, "100")
	t.Setenv(ShortHashEnv, "abcdef12")

	server := New("")
	response := server.Serve(Params{Method: http.MethodGet, Path: "/api/upgrade/current"})
	require.Equal(t, http.StatusOK, response.Status)
	require.Equal(t, "no-store", response.Headers["Cache-Control"])
	payload := decodeResponse(t, response)
	require.Equal(t, "v1.2.3", payload["version"])
	require.Equal(t, float64(42), payload["build_id"])
	require.Equal(t, float64(100), payload["total_build"])
	require.Equal(t, "abcdef12", payload["short_hash"])
	require.Equal(t, "8c1f5a14-1111-4ddd-8aaa-0123456789ab", payload["instance_id"])
}

func TestMissingConfigPathIsGuarded(t *testing.T) {
	t.Setenv(ConfigPathEnv, "")
	_, err := NewFromEnv()
	require.Error(t, err)

	t.Setenv(ConfigPathEnv, filepath.Join(t.TempDir(), "missing.ini"))
	_, err = NewFromEnv()
	require.Error(t, err)
}

func TestReleaseResponseMergesReleaseAndRuntimeInfo(t *testing.T) {
	published := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	server := &Server{
		configPath: writeSettingsFile(t),
		release: func(channel string) (version.TRelease, error) {
			require.Equal(t, "stable", channel)
			return version.TRelease{
				TagName: "v9.9.9", Name: "v9.9.9", PublishedAt: published,
			}, nil
		},
		runtimeInfo: func() (version.RuntimeInfo, error) {
			return version.RuntimeInfo{
				OS: "linux", Arch: "amd64", ExPath: "/usr/local/bin/nginx-ui",
				CurVersion: &version.Info{Version: "v9.9.9"},
			}, nil
		},
	}
	response := server.Serve(Params{
		Method: http.MethodGet, Path: "/api/upgrade/release", Query: "channel=stable",
	})
	require.Equal(t, http.StatusOK, response.Status)
	payload := decodeResponse(t, response)
	require.Equal(t, "v9.9.9", payload["tag_name"])
	require.Equal(t, "linux", payload["os"])
	require.Equal(t, "amd64", payload["arch"])
	require.Equal(t, "/usr/local/bin/nginx-ui", payload["ex_path"])
	curVersion := payload["cur_version"].(map[string]any)
	require.Equal(t, "v9.9.9", curVersion["version"])
}

func writeSettingsFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(path, []byte("[server]\nPort = 9000\n"), 0o644))
	return path
}

func setupChannelSettings(t *testing.T) (*Server, string) {
	t.Helper()
	path := writeSettingsFile(t)
	originalChannel := settings.NodeSettings.UpgradeChannel
	originalConfPath := cSettings.ConfPath
	t.Cleanup(func() {
		settings.NodeSettings.UpgradeChannel = originalChannel
		cSettings.ConfPath = originalConfPath
	})
	t.Setenv(ConfigPathEnv, path)
	server, err := NewFromEnv()
	require.NoError(t, err)
	return server, path
}

func TestChannelReadAndSavePersistToTheCoreConfiguration(t *testing.T) {
	server, path := setupChannelSettings(t)

	response := server.Serve(Params{Method: http.MethodGet, Path: "/api/upgrade/channel"})
	require.Equal(t, http.StatusOK, response.Status)
	require.Equal(t, "stable", decodeResponse(t, response)["channel"])

	response = server.Serve(Params{
		Method: http.MethodPost, Path: "/api/upgrade/channel",
		Body: `{"channel":"prerelease"}`,
	})
	require.Equal(t, http.StatusOK, response.Status)
	require.Equal(t, "prerelease", decodeResponse(t, response)["channel"])

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(raw), "UpgradeChannel")
	require.Contains(t, string(raw), "prerelease")

	// A second worker process reads the value from disk, so a request routed
	// to another worker sees the saved channel.
	response = server.Serve(Params{Method: http.MethodGet, Path: "/api/upgrade/channel"})
	require.Equal(t, "prerelease", decodeResponse(t, response)["channel"])
}

func TestSaveChannelRejectsUnknownValues(t *testing.T) {
	server, _ := setupChannelSettings(t)
	for _, body := range []string{`{"channel":"nightly"}`, `{"channel":""}`, `not-json`} {
		response := server.Serve(Params{
			Method: http.MethodPost, Path: "/api/upgrade/channel", Body: body,
		})
		require.Equal(t, http.StatusNotAcceptable, response.Status, body)
		payload := decodeResponse(t, response)
		require.Equal(t, "validate", payload["scope"])
		require.Contains(t, payload, "errors")
	}
}

func TestUnknownPathAnswersNotFound(t *testing.T) {
	server := New("")
	response := server.Serve(Params{Method: http.MethodGet, Path: "/api/upgrade/nope"})
	require.Equal(t, http.StatusNotFound, response.Status)
}
