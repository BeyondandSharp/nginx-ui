package settings

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// enableAgentModeForTest turns agent mode on for one test and restores the
// previous state afterwards.
func enableAgentModeForTest(t *testing.T) {
	t.Helper()
	original := agentmode.Enabled()
	t.Cleanup(func() {
		if original {
			agentmode.Enable()
			return
		}
		agentmode.Disable()
	})
	agentmode.Enable()
}

func postBulkSettings(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()

	router := gin.New()
	router.POST("/api/settings", SaveSettings)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewBufferString(body))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)
	return recorder
}

// TestAgentModeRejectsControllerOnlySettingsSections covers the agent write
// policy: a controller may configure the node-side capabilities on its agent,
// while the groups describing the controller itself stay with the controller.
func TestAgentModeRejectsControllerOnlySettingsSections(t *testing.T) {
	useTempSettingsFile(t)
	enableAgentModeForTest(t)

	for _, section := range []string{
		"app", "server", "auth", "openai", "oidc", "casdoor", "webauthn", "database", "listener",
	} {
		t.Run("rejects "+section, func(t *testing.T) {
			recorder := postSection(t, section, `{}`)
			require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
			assert.Contains(t, recorder.Body.String(), "controller-only")
		})
	}

	for _, section := range []string{
		"cert", "http", "logrotate", "nginx", "node", "plugin", "site_check", "upstream_check",
	} {
		t.Run("allows "+section, func(t *testing.T) {
			recorder := postSection(t, section, `{}`)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		})
	}
}

// TestAgentModeBulkSettingsRejectsControllerOnlySections keeps the combined
// endpoint in step with the per-section one.
func TestAgentModeBulkSettingsRejectsControllerOnlySections(t *testing.T) {
	useTempSettingsFile(t)
	enableAgentModeForTest(t)

	t.Run("controller-only section is refused", func(t *testing.T) {
		recorder := postBulkSettings(t, `{"server":{"port":9000}}`)
		require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
		assert.Contains(t, recorder.Body.String(), "server")
	})

	t.Run("node-side sections are accepted", func(t *testing.T) {
		recorder := postBulkSettings(t, `{"cert":{},"http":{},"nginx":{},"node":{}}`)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	})
}
