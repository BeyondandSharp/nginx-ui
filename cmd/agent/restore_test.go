package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type restoreZipEntry struct {
	name    string
	content string
	mode    os.FileMode
}

// buildRestoreZip builds an in-memory zip archive. A zero mode is a regular
// file with the default permissions; os.ModeSymlink entries carry their target
// in content.
func buildRestoreZip(t *testing.T, entries []restoreZipEntry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, entry := range entries {
		mode := entry.mode
		if mode == 0 {
			mode = 0o644
		}
		header := &zip.FileHeader{Name: entry.name, Method: zip.Store}
		header.SetMode(mode)
		data, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("create archive entry %q: %v", entry.name, err)
		}
		if _, err := data.Write([]byte(entry.content)); err != nil {
			t.Fatalf("write archive entry %q: %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close archive: %v", err)
	}
	return buffer.Bytes()
}

func buildRestoreRequest(t *testing.T, entries []restoreZipEntry, apply string, exclude []string) restoreRequest {
	t.Helper()
	return restoreRequest{
		NginxZip: base64.StdEncoding.EncodeToString(buildRestoreZip(t, entries)),
		Apply:    apply,
		Exclude:  exclude,
	}
}

func callRestore(t *testing.T, s *server, request restoreRequest) *httptestResponse {
	t.Helper()
	recorder := doHandler(s.handleRestore, http.MethodPost, "/api/agent/restore", request)
	return newHTTPTestResponse(recorder.Code, recorder.Body.Bytes(), recorder.Header())
}

func callRestoreBody(t *testing.T, s *server, body io.Reader) *httptestResponse {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/agent/restore", body)
	recorder := httptest.NewRecorder()
	s.handleRestore(recorder, request)
	return newHTTPTestResponse(recorder.Code, recorder.Body.Bytes(), recorder.Header())
}

func decodeRestore(t *testing.T, response *httptestResponse) restoreResponse {
	t.Helper()
	var value restoreResponse
	if err := json.Unmarshal(response.body, &value); err != nil {
		t.Fatalf("decode restore response %q: %v", response.body, err)
	}
	return value
}

func assertNoStagingLeftovers(t *testing.T, confDir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(confDir))
	if err != nil {
		t.Fatalf("read conf dir parent: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".nginx-ui-nginx-restore-") {
			t.Fatalf("staging directory %q was not cleaned up", entry.Name())
		}
	}
}

func TestRestoreReplacesTreeWholesale(t *testing.T) {
	s, confDir := newTestServer(t)
	testCalls, reloadCalls := countNginxCalls(s)

	writeTestFile(t, filepath.Join(confDir, "nginx.conf"), "old node config", 0o644)
	writeTestFile(t, filepath.Join(confDir, "sites-available", "node-only"), "node only", 0o644)
	writeTestFile(t, filepath.Join(confDir, "ssl", "node-only.crt"), "cert", 0o600)

	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "events {}\n"},
		{name: "sites-available/site", content: "server {}\n"},
	}, "", nil))
	if response.code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	assertKeys(t, response.body, "restored", "conf_dir", "excluded", "test", "reload")

	body := decodeRestore(t, response)
	if !body.Restored {
		t.Fatalf("restored = false")
	}
	if body.ConfDir != confDir {
		t.Fatalf("conf_dir = %q, want %q", body.ConfDir, confDir)
	}
	if body.Excluded == nil || len(body.Excluded) != 0 {
		t.Fatalf("excluded = %v, want an empty list", body.Excluded)
	}
	if body.Test == nil || body.Reload == nil {
		t.Fatalf("default apply mode must test and reload: %+v", body)
	}
	if body.Test.Level != levelInfo {
		t.Fatalf("test level = %d, want %d", body.Test.Level, levelInfo)
	}
	if *testCalls != 1 || *reloadCalls != 1 {
		t.Fatalf("nginx calls = %d/%d, want 1/1", *testCalls, *reloadCalls)
	}

	if got := readTestFile(t, filepath.Join(confDir, "nginx.conf")); got != "events {}\n" {
		t.Fatalf("nginx.conf = %q", got)
	}
	if _, err := os.Stat(filepath.Join(confDir, "sites-available", "site")); err != nil {
		t.Fatalf("new archive entry missing: %v", err)
	}
	// A file that only existed on the node must be gone: the restore replaces
	// the whole tree instead of merging.
	for _, gone := range []string{"sites-available/node-only", "ssl/node-only.crt"} {
		if _, err := os.Lstat(filepath.Join(confDir, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q survived the wholesale replacement: %v", gone, err)
		}
	}
	assertNoStagingLeftovers(t, confDir)
}

func TestRestoreApplyModes(t *testing.T) {
	t.Run("test", func(t *testing.T) {
		s, confDir := newTestServer(t)
		testCalls, reloadCalls := countNginxCalls(s)

		response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
			{name: "nginx.conf", content: "events {}\n"},
		}, applyModeTest, nil))
		if response.code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", response.code, response.body)
		}
		assertNoKeys(t, response.body, "reload")

		body := decodeRestore(t, response)
		if body.Test == nil || body.Reload != nil {
			t.Fatalf("test mode response = %+v", body)
		}
		if *testCalls != 1 || *reloadCalls != 0 {
			t.Fatalf("nginx calls = %d/%d, want 1/0", *testCalls, *reloadCalls)
		}
		// apply=test leaves the new tree in place after a successful check.
		if got := readTestFile(t, filepath.Join(confDir, "nginx.conf")); got != "events {}\n" {
			t.Fatalf("nginx.conf = %q", got)
		}
	})

	t.Run("none", func(t *testing.T) {
		s, confDir := newTestServer(t)
		testCalls, reloadCalls := countNginxCalls(s)

		response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
			{name: "nginx.conf", content: "events {}\n"},
		}, applyModeNone, nil))
		if response.code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", response.code, response.body)
		}
		assertKeys(t, response.body, "restored", "conf_dir", "excluded")
		assertNoKeys(t, response.body, "test", "reload")
		if *testCalls != 0 || *reloadCalls != 0 {
			t.Fatalf("apply=none must not touch nginx: %d/%d", *testCalls, *reloadCalls)
		}
		if got := readTestFile(t, filepath.Join(confDir, "nginx.conf")); got != "events {}\n" {
			t.Fatalf("nginx.conf = %q", got)
		}
	})
}

func TestRestoreExcludesArchiveEntries(t *testing.T) {
	s, confDir := newTestServer(t)

	request := buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "events {}\n"},
		{name: "conf.d/nginx-ui.conf", content: "proxy_pass http://127.0.0.1:9000;\n"},
		{name: "conf.d/site.conf", content: "server {}\n"},
	}, "", []string{"conf.d/nginx-ui.conf", "conf.d/not-in-archive.conf"})

	response := callRestore(t, s, request)
	if response.code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	body := decodeRestore(t, response)
	if len(body.Excluded) != 1 || body.Excluded[0] != "conf.d/nginx-ui.conf" {
		t.Fatalf("excluded = %v, want [conf.d/nginx-ui.conf]", body.Excluded)
	}
	if _, err := os.Stat(filepath.Join(confDir, "conf.d", "nginx-ui.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("excluded entry was restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(confDir, "conf.d", "site.conf")); err != nil {
		t.Fatalf("kept entry missing: %v", err)
	}

	// An exclude that matches nothing is not an error and drops nothing.
	response = callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "events {}\n"},
		{name: "conf.d/nginx-ui.conf", content: "restored again"},
	}, "", []string{"conf.d/not-in-archive.conf"}))
	if response.code != http.StatusOK {
		t.Fatalf("absent exclude: status = %d, body = %s", response.code, response.body)
	}
	body = decodeRestore(t, response)
	if body.Excluded == nil || len(body.Excluded) != 0 {
		t.Fatalf("absent exclude: excluded = %v", body.Excluded)
	}
	if got := readTestFile(t, filepath.Join(confDir, "conf.d", "nginx-ui.conf")); got != "restored again" {
		t.Fatalf("absent exclude dropped an entry: %q", got)
	}
}

func TestRestoreNginxTestFailureRollsBack(t *testing.T) {
	s, confDir := newTestServer(t)
	var reloads int32
	s.nginx.testFn = func() (string, error) {
		return "nginx: [emerg] unknown directive \"broken\"", errors.New("exit status 1")
	}
	s.nginx.reloadFn = func() (string, error) {
		reloads++
		return "", nil
	}

	writeTestFile(t, filepath.Join(confDir, "nginx.conf"), "original", 0o644)
	writeTestFile(t, filepath.Join(confDir, "node-only.conf"), "keep", 0o644)

	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "broken"},
	}, applyModeReload, nil))
	if response.code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	body := response.errorBody(t)
	if body.Scope != "nginx" || body.Code != 50000 || body.Message != "nginx error: {0}" {
		t.Fatalf("error body = %+v", body)
	}
	if len(body.Params) != 1 || !strings.Contains(body.Params[0], "unknown directive") {
		t.Fatalf("error params = %v", body.Params)
	}
	if reloads != 0 {
		t.Fatalf("reload ran %d times after a failed test", reloads)
	}
	// The old tree is back, including the file that only existed on the node.
	if got := readTestFile(t, filepath.Join(confDir, "nginx.conf")); got != "original" {
		t.Fatalf("rolled back nginx.conf = %q", got)
	}
	if got := readTestFile(t, filepath.Join(confDir, "node-only.conf")); got != "keep" {
		t.Fatalf("node-only.conf = %q", got)
	}
	assertNoStagingLeftovers(t, confDir)
}

func TestRestoreReloadFailureRetriesOnceAndRollsBack(t *testing.T) {
	s, confDir := newTestServer(t)
	var tests, reloads int32
	s.nginx.testFn = func() (string, error) {
		tests++
		return "nginx: configuration file test is successful", nil
	}
	s.nginx.reloadFn = func() (string, error) {
		reloads++
		return "nginx: [error] reload failed", errors.New("exit status 1")
	}

	writeTestFile(t, filepath.Join(confDir, "nginx.conf"), "original", 0o644)

	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "new"},
	}, applyModeReload, nil))
	if response.code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	body := response.errorBody(t)
	if body.Scope != "nginx" || body.Code != 50000 {
		t.Fatalf("error body = %+v", body)
	}
	if len(body.Params) != 1 || !strings.Contains(body.Params[0], "reload failed") {
		t.Fatalf("error params = %v", body.Params)
	}
	// The reload is retried once after the rollback, with a test in between.
	if tests != 2 || reloads != 2 {
		t.Fatalf("nginx calls = %d/%d, want 2/2", tests, reloads)
	}
	if got := readTestFile(t, filepath.Join(confDir, "nginx.conf")); got != "original" {
		t.Fatalf("rolled back nginx.conf = %q", got)
	}
}

func TestRestoreInvalidRequests(t *testing.T) {
	s, confDir := newTestServer(t)
	writeTestFile(t, filepath.Join(confDir, "nginx.conf"), "original", 0o644)
	validZip := base64.StdEncoding.EncodeToString(buildRestoreZip(t, []restoreZipEntry{
		{name: "nginx.conf", content: "new"},
	}))

	cases := []struct {
		name    string
		request restoreRequest
	}{
		{"missing zip", restoreRequest{}},
		{"invalid apply mode", restoreRequest{NginxZip: validZip, Apply: "sometimes"}},
		{"malformed base64", restoreRequest{NginxZip: "!!!not-base64!!!"}},
		{"malformed zip", restoreRequest{NginxZip: base64.StdEncoding.EncodeToString([]byte("definitely not a zip"))}},
		{"traversal entry", restoreRequest{NginxZip: base64.StdEncoding.EncodeToString(buildRestoreZip(t, []restoreZipEntry{
			{name: "../escape.conf", content: "pwned"},
		}))}},
		{"duplicate entry", restoreRequest{NginxZip: base64.StdEncoding.EncodeToString(buildRestoreZip(t, []restoreZipEntry{
			{name: "nginx.conf", content: "one"},
			{name: "nginx.conf", content: "two"},
		}))}},
		{"escaping absolute symlink", restoreRequest{NginxZip: base64.StdEncoding.EncodeToString(buildRestoreZip(t, []restoreZipEntry{
			{name: "nginx.conf", content: "events {}"},
			{name: "escape", content: "/etc/passwd", mode: os.ModeSymlink | 0o777},
		}))}},
		{"escaping relative symlink", restoreRequest{NginxZip: base64.StdEncoding.EncodeToString(buildRestoreZip(t, []restoreZipEntry{
			{name: "nginx.conf", content: "events {}"},
			{name: "escape", content: "../../outside", mode: os.ModeSymlink | 0o777},
		}))}},
	}
	invalidExcludes := []string{"", ".", "..", "a/../b", "/absolute.conf", `a\b.conf`, "a\x00b.conf", "a//b.conf", "conf.d/", "C:/nginx.conf"}
	for _, exclude := range invalidExcludes {
		cases = append(cases, struct {
			name    string
			request restoreRequest
		}{fmt.Sprintf("invalid exclude %q", exclude), restoreRequest{NginxZip: validZip, Exclude: []string{exclude}}})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := callRestore(t, s, tc.request)
			if response.code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", response.code, response.body)
			}
			body := response.errorBody(t)
			if body.Scope != "files" || body.Code != 40000 {
				t.Fatalf("error body = %+v", body)
			}
		})
	}

	// None of the rejected requests may have replaced the tree.
	if got := readTestFile(t, filepath.Join(confDir, "nginx.conf")); got != "original" {
		t.Fatalf("a rejected request changed nginx.conf to %q", got)
	}
}

// repeatingReader yields the same byte forever without allocating a body.
type repeatingReader byte

func (r repeatingReader) Read(p []byte) (int, error) {
	for index := range p {
		p[index] = byte(r)
	}
	return len(p), nil
}

func TestRestoreOversizedBody(t *testing.T) {
	s, _ := newTestServer(t)
	body := io.MultiReader(
		strings.NewReader(`{"nginx_zip":"`),
		io.LimitReader(repeatingReader('A'), maxRestoreBodyBytes),
	)
	response := callRestoreBody(t, s, body)
	if response.code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
}

// buildOversizedArchive declares a single entry that expands beyond the
// uncompressed size limit without writing the payload.
func buildOversizedArchive(t *testing.T, size uint64) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	header := &zip.FileHeader{Name: "huge.conf", Method: zip.Store}
	header.UncompressedSize64 = size
	header.CompressedSize64 = 0
	if _, err := writer.CreateRaw(header); err != nil {
		t.Fatalf("create raw archive entry: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close archive: %v", err)
	}
	return buffer.Bytes()
}

func TestRestoreArchiveBombGuards(t *testing.T) {
	t.Run("uncompressed size", func(t *testing.T) {
		s, confDir := newTestServer(t)
		writeTestFile(t, filepath.Join(confDir, "nginx.conf"), "original", 0o644)
		response := callRestore(t, s, restoreRequest{
			NginxZip: base64.StdEncoding.EncodeToString(buildOversizedArchive(t, maxRestoreUncompressedBytes+1)),
		})
		if response.code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, body = %s", response.code, response.body)
		}
		if got := readTestFile(t, filepath.Join(confDir, "nginx.conf")); got != "original" {
			t.Fatalf("a rejected archive changed nginx.conf to %q", got)
		}
	})

	t.Run("entry count", func(t *testing.T) {
		s, _ := newTestServer(t)
		entries := make([]restoreZipEntry, maxRestoreEntries+1)
		for index := range entries {
			entries[index] = restoreZipEntry{name: fmt.Sprintf("d/f%06d", index), content: ""}
		}
		response := callRestore(t, s, buildRestoreRequest(t, entries, applyModeNone, nil))
		if response.code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, body = %s", response.code, response.body)
		}
	})
}

func TestRestoreBusy(t *testing.T) {
	s, _ := newTestServer(t)
	s.applyLockTimeout = 30 * time.Millisecond
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "new"},
	}, "", nil))
	if response.code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	if got := response.header.Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q", got)
	}
}

func TestRestoreLeavesSiblingDirectoryUntouched(t *testing.T) {
	s, confDir := newTestServer(t)
	sibling := filepath.Join(filepath.Dir(confDir), "nginx-ui")
	writeTestFile(t, filepath.Join(sibling, "app.ini"), "[server]\nport = 9000\n", 0o600)
	writeTestFile(t, filepath.Join(sibling, "database.db"), "sibling data", 0o600)

	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "new"},
	}, "", nil))
	if response.code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	if got := readTestFile(t, filepath.Join(sibling, "app.ini")); !strings.Contains(got, "port = 9000") {
		t.Fatalf("sibling app.ini was touched: %q", got)
	}
	if got := readTestFile(t, filepath.Join(sibling, "database.db")); got != "sibling data" {
		t.Fatalf("sibling database.db was touched: %q", got)
	}
}

func TestRestoreRewritesAbsoluteConfSymlink(t *testing.T) {
	s, confDir := newTestServer(t)
	absolute := filepath.Join(confDir, "sites-available", "site.conf")

	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "sites-available/site.conf", content: "server {}\n"},
		{name: "sites-enabled/site", content: absolute, mode: os.ModeSymlink | 0o777},
	}, "", nil))
	if response.code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	link := filepath.Join(confDir, "sites-enabled", "site")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("read restored symlink: %v", err)
	}
	expected := filepath.Join("..", "sites-available", "site.conf")
	if target != expected {
		t.Fatalf("symlink target = %q, want %q", target, expected)
	}
	if _, err := os.Stat(link); err != nil {
		t.Fatalf("restored symlink does not resolve: %v", err)
	}
}

func TestRestorePreservesAbsoluteModulesSymlink(t *testing.T) {
	s, _ := newTestServer(t)
	modulesDir := t.TempDir()
	script := filepath.Join(t.TempDir(), "nginx")
	writeTestFile(t, script, "#!/bin/sh\necho \"configure arguments: --modules-path="+modulesDir+"\"\n", 0o755)
	s.cfg.NginxSbinPath = script

	if got := s.nginx.modulesPath(); got != modulesDir {
		t.Fatalf("modulesPath() = %q, want %q", got, modulesDir)
	}

	absolute := filepath.Join(modulesDir, "ngx_http_js_module.so")
	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "events {}"},
		{name: "modules-enabled/js.conf", content: absolute, mode: os.ModeSymlink | 0o777},
	}, "", nil))
	if response.code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	target, err := os.Readlink(filepath.Join(s.nginx.confDir(), "modules-enabled", "js.conf"))
	if err != nil {
		t.Fatalf("read restored module symlink: %v", err)
	}
	if target != absolute {
		t.Fatalf("module symlink target = %q, want the absolute %q", target, absolute)
	}
}

func TestRestoreRouteRequiresNodeAuth(t *testing.T) {
	s := newRoutedTestServer(t)
	handler := s.routes()

	raw, err := json.Marshal(buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "events {}"},
	}, "", nil))
	if err != nil {
		t.Fatalf("marshal restore request: %v", err)
	}

	newRequest := func(authenticated bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/agent/restore", bytes.NewReader(raw))
		if authenticated {
			request.Header.Set(legacySecretHeader, "test-node-secret")
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	if recorder := newRequest(false); recorder.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated restore = %d, want 403", recorder.Code)
	}
	if recorder := newRequest(true); recorder.Code != http.StatusOK {
		t.Fatalf("authenticated restore = %d: %s", recorder.Code, recorder.Body.String())
	}
}

func TestRestoreRefusesRootConfigDir(t *testing.T) {
	s, _ := newTestServer(t)
	s.cfg.NginxConfigDir = string(filepath.Separator)

	response := callRestore(t, s, buildRestoreRequest(t, []restoreZipEntry{
		{name: "nginx.conf", content: "events {}"},
	}, applyModeNone, nil))
	if response.code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	body := response.errorBody(t)
	if body.Scope != "files" || body.Code != 50000 {
		t.Fatalf("error body = %+v", body)
	}
}
