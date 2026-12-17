package agentnode

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// frontendAgentAsset is the TypeScript contract the Go side must not drift
// from. Tests run with the package directory as the working directory.
var frontendAgentAsset = filepath.Join("..", "..", "app", "src", "api", "agent.ts")

func readFrontendAgentAsset(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(frontendAgentAsset)
	require.NoError(t, err, "the frontend agent contract must be readable")
	return string(data)
}

// TestAllUICapabilitiesMatchFrontend keeps the Go and TypeScript capability
// vocabularies identical, including order. AGENT_CAPABILITIES is the frontend
// gate vocabulary; a name that only exists on one side would either hide a
// working page or show a page that always fails.
func TestAllUICapabilitiesMatchFrontend(t *testing.T) {
	source := readFrontendAgentAsset(t)

	block := regexp.MustCompile(`(?s)AGENT_CAPABILITIES\s*=\s*\[(.*?)\]\s*as\s+const`).
		FindStringSubmatch(source)
	require.Len(t, block, 2, "AGENT_CAPABILITIES must be declared as a const array")

	quoted := regexp.MustCompile(`['"]([^'"]+)['"]`)
	matches := quoted.FindAllStringSubmatch(block[1], -1)
	frontend := make([]string, 0, len(matches))
	for _, match := range matches {
		frontend = append(frontend, match[1])
	}
	require.NotEmpty(t, frontend)

	assert.Equal(t, frontend, AllUICapabilities())
}

// TestSupportedProtocolsMatchFrontend keeps the accepted protocol numbers in
// step with the TypeScript contract.
func TestSupportedProtocolsMatchFrontend(t *testing.T) {
	source := readFrontendAgentAsset(t)

	block := regexp.MustCompile(`SUPPORTED_AGENT_PROTOCOLS\s*=\s*\[([^\]]*)\]\s*as\s+const`).
		FindStringSubmatch(source)
	require.Len(t, block, 2, "SUPPORTED_AGENT_PROTOCOLS must be declared as a const array")

	var frontend []int
	for _, part := range strings.Split(block[1], ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		value, err := strconv.Atoi(part)
		require.NoError(t, err)
		frontend = append(frontend, value)
	}

	assert.Equal(t, frontend, SupportedProtocols())
	assert.Contains(t, SupportedProtocols(), 1)
	assert.Contains(t, SupportedProtocols(), agentproto.Protocol)
}

// TestLegacyCapabilitiesKeepFullFeatures asserts the legacy full-binary agent
// mode keeps advertising the features it really serves. Without them the new
// frontend gates would hide working pages on an existing agent.
func TestLegacyCapabilitiesKeepFullFeatures(t *testing.T) {
	legacy := agentmode.Capabilities()
	for _, capability := range []string{
		UICapLogsIndex, UICapSiteNavigation, UICapSiteMaintenance, UICapNginxPerformance,
	} {
		assert.Contains(t, legacy, capability)
	}

	primitives := agentproto.Capabilities()
	for _, capability := range []string{
		"logs_index", UICapSiteNavigation, UICapSiteMaintenance, UICapNginxPerformance,
	} {
		assert.NotContains(t, primitives, capability)
	}
}

func TestUICapabilitiesMapping(t *testing.T) {
	full := &Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  agentproto.Capabilities(),
	}
	assert.Equal(t, []string{
		UICapAnalytic,
		UICapNginx,
		UICapConfig,
		UICapSites,
		UICapUpstream,
		UICapSelfCheck,
		UICapAcme,
		UICapLogs,
		UICapRestore,
		UICapUpgrade,
	}, UICapabilities(full))

	// The upgrade primitive is mapped since M2: the controller serves the
	// upgrade page itself. The full-instance-only capabilities and logs_index
	// never apply to a standalone agent.
	for _, hidden := range []string{
		UICapLogsIndex,
		UICapSiteNavigation,
		UICapSiteMaintenance,
		UICapNginxPerformance,
	} {
		assert.NotContains(t, UICapabilities(full), hidden)
	}

	// A site page needs the agent to report the file write primitive too, and
	// the upstream page needs the probe primitive.
	incomplete := &Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities:  []string{agentproto.CapAnalytic, agentproto.CapSites, agentproto.CapProbe},
	}
	assert.Equal(t, []string{UICapAnalytic}, UICapabilities(incomplete))

	// logs_index and the full-instance only capabilities are never mapped: a
	// standalone agent has no log index, site monitor or performance collector.
	stray := &Info{
		AgentMode:     true,
		AgentProtocol: agentproto.Protocol,
		Capabilities: []string{
			agentproto.CapLogs, UICapLogsIndex, UICapSiteNavigation,
			UICapSiteMaintenance, UICapNginxPerformance,
		},
	}
	assert.Equal(t, []string{UICapLogs}, UICapabilities(stray))

	assert.Nil(t, UICapabilities(nil))

	all := AllUICapabilities()
	for _, capability := range append(UICapabilities(full), UICapabilities(stray)...) {
		assert.Contains(t, all, capability)
	}
}

func TestIsStandaloneAgent(t *testing.T) {
	assert.False(t, IsStandaloneAgent(nil))
	assert.False(t, IsStandaloneAgent(&Info{AgentMode: false, AgentProtocol: agentproto.Protocol}))
	assert.False(t, IsStandaloneAgent(&Info{AgentMode: true, AgentProtocol: 1}))
	assert.True(t, IsStandaloneAgent(&Info{AgentMode: true, AgentProtocol: agentproto.Protocol}))
	assert.True(t, IsStandaloneAgent(&Info{AgentMode: true, AgentProtocol: agentproto.Protocol + 1}))
}
