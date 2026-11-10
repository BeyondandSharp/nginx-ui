package agentmodules

import "testing"

// TestNginxManagementNodeSpec pins the bundled spec the controller installs on
// a runtime node before it dispatches the nginx-management surface.
func TestNginxManagementNodeSpec(t *testing.T) {
	spec, ok := specByName("nginx-management-node")
	if !ok {
		t.Fatal("nginx-management-node is not a bundled node module")
	}
	if spec.Version != "1.0.0" || spec.APIVersion != "action.v1" || spec.Runtime != "worker" {
		t.Fatalf("unexpected contract: version=%q api=%q runtime=%q", spec.Version, spec.APIVersion, spec.Runtime)
	}
	if spec.Entry != "nginx-management-node-module" || spec.Artifact != "nginx-management-node-module" {
		t.Fatalf("unexpected entry/artifact: %q/%q", spec.Entry, spec.Artifact)
	}
	if len(spec.Permissions) != 2 || spec.Permissions[0] != "action" || spec.Permissions[1] != "http" {
		t.Fatalf("permissions = %v, want [action http]", spec.Permissions)
	}
	if len(spec.Provides) != 1 || spec.Provides[0] != "nginx-management" {
		t.Fatalf("provides = %v, want [nginx-management]", spec.Provides)
	}

	seen := 0
	for _, item := range specs() {
		if item.Name == "nginx-management-node" {
			seen++
		}
	}
	if seen != 1 {
		t.Fatalf("nginx-management-node appears %d times in specs(), want 1", seen)
	}
}
