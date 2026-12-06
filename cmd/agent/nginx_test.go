package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

type nginxStatusResponse struct {
	Running bool   `json:"running"`
	PID     int    `json:"pid"`
	Level   int    `json:"level"`
	Message string `json:"message"`
}

func TestNginxStatusIncludesPID(t *testing.T) {
	s, confDir := newTestServer(t)
	pidPath := filepath.Join(confDir, "nginx.pid")
	writeTestFile(t, pidPath, strconv.Itoa(os.Getpid())+"\n", 0o644)

	recorder := doHandler(s.handleNginxStatus, http.MethodGet, "/api/nginx/status", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var response nginxStatusResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if response.PID != os.Getpid() {
		t.Fatalf("pid = %d, want %d", response.PID, os.Getpid())
	}
	if !response.Running {
		t.Fatalf("running = false for a live pid")
	}

	// A missing pid file reports pid 0.
	if err := os.Remove(pidPath); err != nil {
		t.Fatalf("remove pid file: %v", err)
	}
	recorder = doHandler(s.handleNginxStatus, http.MethodGet, "/api/nginx/status", nil)
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if response.PID != 0 {
		t.Fatalf("pid = %d after removing the pid file, want 0", response.PID)
	}

	// A malformed pid file is ignored.
	writeTestFile(t, pidPath, "not-a-pid", 0o644)
	recorder = doHandler(s.handleNginxStatus, http.MethodGet, "/api/nginx/status", nil)
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if response.PID != 0 {
		t.Fatalf("pid = %d for a malformed pid file, want 0", response.PID)
	}
}

func TestNginxControlIsInjectable(t *testing.T) {
	s, _ := newTestServer(t)
	s.nginx.testFn = func() (string, error) { return "test-output", nil }
	s.nginx.reloadFn = func() (string, error) { return "reload-output", nil }

	output, err := s.nginx.test()
	if err != nil || output != "test-output" {
		t.Fatalf("test() = %q, %v", output, err)
	}
	output, err = s.nginx.reload()
	if err != nil || output != "reload-output" {
		t.Fatalf("reload() = %q, %v", output, err)
	}

	recorder := doHandler(s.handleNginxTest, http.MethodPost, "/api/nginx/test", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("test handler status = %d", recorder.Code)
	}
}
