package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/gin-gonic/gin"
)

// controllerOnlySettingsSections lists the settings groups that describe the
// controller itself. A controller node must never write them, because they
// configure the UI, authentication, accounts and the controller listener.
// Every other group configures a node-side capability an agent serves.
var controllerOnlySettingsSections = map[string]struct{}{
	"app":      {},
	"server":   {},
	"auth":     {},
	"openai":   {},
	"oidc":     {},
	"casdoor":  {},
	"webauthn": {},
	"database": {},
	"listener": {},
}

func agentSectionWritable(name string) bool {
	_, controllerOnly := controllerOnlySettingsSections[name]
	return !controllerOnly
}

func rejectAgentSettingsSection(c *gin.Context, name string) {
	c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
		"message": fmt.Sprintf("Agent mode does not allow saving the controller-only settings section %q", name),
	})
}

// rejectForbiddenAgentSection aborts the request when agent mode does not
// allow saving the named section. It reports whether it aborted.
func rejectForbiddenAgentSection(c *gin.Context, name string) bool {
	if !agentmode.Enabled() || agentSectionWritable(name) {
		return false
	}
	rejectAgentSettingsSection(c, name)
	return true
}

// rejectAgentBulkSettingsSections refuses a combined settings save that names
// a controller-only section. The body is inspected before binding and then
// restored, because binding consumes it.
func rejectAgentBulkSettingsSections(c *gin.Context) bool {
	if !agentmode.Enabled() || c.Request.Body == nil {
		return false
	}

	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"message": "Failed to read the settings payload"})
		return true
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))

	var sections map[string]json.RawMessage
	if err := json.Unmarshal(body, &sections); err != nil {
		// A malformed payload is reported by the normal binding step.
		return false
	}
	for name := range sections {
		if !agentSectionWritable(name) {
			rejectAgentSettingsSection(c, name)
			return true
		}
	}
	return false
}
