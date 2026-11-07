package modules

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// capabilityRunner is a local module host with a fixed module list.
type capabilityRunner struct {
	emptyRunner
	modules []nodemodule.Module
}

func (r capabilityRunner) Modules() []nodemodule.Module { return r.modules }

func TestCapabilitiesResolveProviders(t *testing.T) {
	nodemodule.SetLocal(capabilityRunner{modules: []nodemodule.Module{
		{Scope: "local", Name: "files", Installed: true, Enabled: true, Active: true, Provides: []string{"files"}},
		{Scope: "local", Name: "cert-store", Installed: true, Enabled: true, Active: true, Provides: []string{"certificates"}, Capabilities: []string{"files"}},
		{Scope: "local", Name: "disabled", Installed: true, Enabled: false, Provides: []string{"metrics"}},
		{Scope: "local", Name: "log-management", Installed: true, Enabled: true, Active: true, Capabilities: []string{"logs"}},
	}})
	t.Cleanup(func() { nodemodule.SetLocal(nil) })
	gin.SetMode(gin.TestMode)

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/modules/capabilities", nil)

	Capabilities(context)

	require.Equal(t, http.StatusOK, recorder.Code)
	var payload struct {
		Capabilities map[string]struct {
			Available bool `json:"available"`
			Providers []struct {
				Module string `json:"module"`
			} `json:"providers"`
		} `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload))
	require.True(t, payload.Capabilities["files"].Available)
	require.Len(t, payload.Capabilities["files"].Providers, 1)
	require.Equal(t, "files", payload.Capabilities["files"].Providers[0].Module)
	require.True(t, payload.Capabilities["certificates"].Available)
	require.False(t, payload.Capabilities["metrics"].Available, "a disabled provider is not available")
	require.False(t, payload.Capabilities["logs"].Available, "a required capability without a provider is disabled")
}
