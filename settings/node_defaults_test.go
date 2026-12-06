package settings

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestApplyNodeDefaultsSetsAgentReleaseDir pins the default release directory
// and makes sure an explicitly configured one is never overwritten.
func TestApplyNodeDefaultsSetsAgentReleaseDir(t *testing.T) {
	original := NodeSettings.AgentReleaseDir
	t.Cleanup(func() { NodeSettings.AgentReleaseDir = original })

	NodeSettings.AgentReleaseDir = ""
	applyNodeDefaults()
	assert.Equal(t, DefaultAgentReleaseDir, NodeSettings.AgentReleaseDir)

	NodeSettings.AgentReleaseDir = "/srv/agent-releases"
	applyNodeDefaults()
	assert.Equal(t, "/srv/agent-releases", NodeSettings.AgentReleaseDir)
}

// TestAgentUpgradeLegacySwitchDefaultsToOff pins decision D4: a production
// controller must not upgrade a node that is not paired.
func TestAgentUpgradeLegacySwitchDefaultsToOff(t *testing.T) {
	var node Node
	assert.False(t, node.AgentUpgradeAllowLegacy)
	assert.False(t, NodeSettings.AgentUpgradeAllowLegacy)
}
