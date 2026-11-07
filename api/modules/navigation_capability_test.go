package modules

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
)

func TestMissingCapabilitiesResolution(t *testing.T) {
	local := map[string]bool{"files": true}
	node := map[string]nodemodule.CapabilityState{
		"logs": {Available: true},
		"dns":  {Available: false},
	}
	missing := missingCapabilities([]string{"files", "logs", "dns", "metrics"}, local, node)
	if len(missing) != 2 || missing[0] != "dns" || missing[1] != "metrics" {
		t.Fatalf("missing = %v, want [dns metrics]", missing)
	}
	if got := missingCapabilities(nil, local, node); len(got) != 0 {
		t.Fatalf("empty requirements produced %v", got)
	}
}
