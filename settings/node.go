package settings

// DefaultAgentReleaseDir is where the controller keeps the manifest and the
// binaries it pushes to standalone agent nodes.
const DefaultAgentReleaseDir = "/usr/local/share/nginx-ui/agent-releases"

type Node struct {
	Name             string `json:"name" binding:"omitempty,safety_text"`
	Secret           string `json:"secret" protected:"true" sensitive:"true"`
	InstanceID       string `json:"instance_id" protected:"true"`
	SkipInstallation bool   `json:"skip_installation" protected:"true"`
	Demo             bool   `json:"demo" protected:"true"`
	UpgradeChannel   string `json:"upgrade_channel" binding:"omitempty,oneof=stable prerelease dev"`
	// AgentReleaseDir is the controller-local directory holding manifest.json
	// and the agent binaries. The controller never downloads a release from
	// the internet to upgrade an agent.
	AgentReleaseDir string `json:"agent_release_dir" binding:"omitempty,safety_text"`
	// AgentUpgradeAllowLegacy permits upgrading a node that still uses the
	// legacy node secret. It exists for local development only: production
	// upgrades require a paired node (decision D4).
	AgentUpgradeAllowLegacy bool   `json:"agent_upgrade_allow_legacy" protected:"true" sensitive:"true"`
	ICPNumber               string `json:"icp_number" binding:"omitempty,safety_text"`
	PublicSecurityNumber    string `json:"public_security_number" binding:"omitempty,safety_text"`
}

var NodeSettings = &Node{}
