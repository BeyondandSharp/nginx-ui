package agent

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

func TestModulePermission(t *testing.T) {
	host, err := NewModuleHostWithRoot(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	host.state = agentapi.ModuleState{Name: "demo", Enabled: true, Active: true, Permissions: []string{"http"}}
	if !host.Permission("http") || host.Permission("websocket") {
		t.Fatal("unexpected permission result")
	}
	host.state.Enabled = false
	if host.Permission("http") {
		t.Fatal("disabled module granted permission")
	}
}
