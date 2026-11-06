package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReadLogPageBytes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGINX_LOG_DIRS", dir)
	path := filepath.Join(dir, "access.log")
	content := bytes.Repeat([]byte("x"), 300)
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}

	result := readLogPage(map[string]any{"path": path, "page": float64(2), "page_size": float64(100)})
	if result["ok"] != true {
		t.Fatalf("unexpected result %v", result)
	}
	if result["content"] != string(content[100:200]) {
		t.Fatalf("unexpected page content %q", result["content"])
	}
	if result["total_pages"] != int64(3) {
		t.Fatalf("unexpected total pages %v", result["total_pages"])
	}

	last := readLogPage(map[string]any{"path": path, "page": float64(0), "page_size": float64(100)})
	if last["page"] != int64(3) || last["content"] != string(content[200:300]) {
		t.Fatalf("unexpected last page %v", last)
	}
}

func TestReadLogPageRejectsUnallowedPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGINX_LOG_DIRS", dir)
	other := t.TempDir()
	path := filepath.Join(other, "access.log")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	result := readLogPage(map[string]any{"path": path})
	if result["ok"] != false || result["error"] != "path_not_allowed" {
		t.Fatalf("unexpected result %v", result)
	}
}

func TestReadLogPageRejectsDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGINX_LOG_DIRS", dir)
	result := readLogPage(map[string]any{"path": dir})
	if result["ok"] != false || result["error"] != "not_regular_file" {
		t.Fatalf("unexpected result %v", result)
	}
}

func TestReadLogPageEmptyFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NGINX_LOG_DIRS", dir)
	path := filepath.Join(dir, "access.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	result := readLogPage(map[string]any{"path": path})
	if result["ok"] != true || result["page"] != int64(1) || result["content"] != "" {
		t.Fatalf("unexpected empty page %v", result)
	}
}
