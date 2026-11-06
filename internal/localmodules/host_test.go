package localmodules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"runtime"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

func TestInstallInvokeDisableRemove(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell plugin test")
	}
	host, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nread line\nprintf '%s' \"$line\"\n")
	sum := sha256.Sum256(script)
	manifest := agentapi.ModuleManifest{
		Name: "demo", Version: "1.0.0", APIVersion: "http.v1",
		Entry: "plugin.sh", SHA256: hex.EncodeToString(sum[:]),
		Env: map[string]string{"DEMO": "1"},
	}
	if _, err := host.Install(manifest, script); err != nil {
		t.Fatal(err)
	}
	out, err := host.InvokeAction(context.Background(), "demo", "ping", map[string]any{"x": "y"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("empty plugin output")
	}
	if err := host.SetEnabled("demo", false); err != nil {
		t.Fatal(err)
	}
	if _, err := host.InvokeAction(context.Background(), "demo", "ping", nil); err == nil {
		t.Fatal("disabled plugin was invoked")
	}
	if err := host.Remove("demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(host.root + "/demo"); !os.IsNotExist(err) {
		t.Fatal("plugin directory survived removal")
	}
}
