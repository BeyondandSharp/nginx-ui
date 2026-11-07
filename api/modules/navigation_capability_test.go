package modules

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
)

func TestMissingCapabilitiesResolution(t *testing.T) {
	local := map[string]bool{"files": true, "settings": true}
	node := map[string]nodemodule.CapabilityState{
		"logs": {Available: true},
		"dns":  {Available: false},
	}
	scopes := map[string]string{"files": "local", "logs": "node", "settings": "local"}
	required := []string{"files", "logs", "settings", "dns"}

	// On a full core the selected node is the local instance, so a node-scoped
	// capability must be provided locally.
	missing := missingCapabilities(required, scopes, local, node, false)
	if len(missing) != 2 || missing[0] != "dns" || missing[1] != "logs" {
		t.Fatalf("local missing = %v, want [dns logs]", missing)
	}

	// On a runtime node, node-scoped capabilities resolve against that node.
	missing = missingCapabilities(required, scopes, local, node, true)
	if len(missing) != 1 || missing[0] != "dns" {
		t.Fatalf("runtime missing = %v, want [dns]", missing)
	}

	// A runtime node without the provider still reports the node-scoped gap.
	node["logs"] = nodemodule.CapabilityState{Available: false}
	missing = missingCapabilities(required, scopes, local, node, true)
	if len(missing) != 2 || missing[0] != "dns" || missing[1] != "logs" {
		t.Fatalf("runtime missing = %v, want [dns logs]", missing)
	}
}

func TestMissingCapabilitiesEmptyRequirements(t *testing.T) {
	if got := missingCapabilities(nil, nil, nil, nil, false); len(got) != 0 {
		t.Fatalf("empty requirements produced %v", got)
	}
}
