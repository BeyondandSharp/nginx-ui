package main

import "os"

// Version information is stamped into the binary at build time:
//
//	-ldflags "-X main.agentVersionValue=<version> \
//	          -X main.agentBuildCommit=<commit> \
//	          -X main.agentBuildTime=<timestamp>"
//
// They stay at their defaults for local builds.
var (
	// agentVersionValue is the release version, e.g. v3.0.6+agent.202612051200.
	agentVersionValue = "dev"
	// agentBuildCommit is the short git commit the binary was built from.
	agentBuildCommit = ""
	// agentBuildTime is the UTC build timestamp.
	agentBuildTime = ""
)

// agentVersion returns the version the agent reports to the controller. An
// explicit NGINX_UI_AGENT_VERSION environment variable wins over the stamped
// value so a package can override it without rebuilding.
func agentVersion() string {
	if version := os.Getenv("NGINX_UI_AGENT_VERSION"); version != "" {
		return version
	}
	return agentVersionValue
}

// agentShortHash is the abbreviated commit exposed by /api/upgrade/current.
func agentShortHash() string {
	return agentBuildCommit
}
