package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
)

func TestCollectReadsConfiguredFiles(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "nginx.conf")
	if err := os.WriteFile(configPath, []byte("worker_processes 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NGINX_CONF_PATH", configPath)
	t.Setenv("NGINX_PID_PATH", filepath.Join(dir, "nginx.pid"))
	t.Setenv("NGINX_STUB_STATUS_URL", "http://127.0.0.1:1/stub_status")

	snapshot := collect(collectorapi.CollectRequest{})
	if snapshot.Config.Content != "worker_processes 2;\n" {
		t.Fatalf("unexpected config content %q", snapshot.Config.Content)
	}
	if snapshot.Nginx.Running {
		t.Fatal("missing PID file cannot report a running nginx")
	}
	if snapshot.CollectedAt.IsZero() {
		t.Fatal("snapshot has no timestamp")
	}
}
