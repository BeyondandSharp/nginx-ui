package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func intPointer(value int) *int { return &value }

func stringPointer(value string) *string { return &value }

func applyFiles(t *testing.T, s *server, request applyRequest) *httptestResponse {
	t.Helper()
	recorder := doHandler(s.handleFilesApply, http.MethodPost, "/api/agent/files/apply", request)
	return newHTTPTestResponse(recorder.Code, recorder.Body.Bytes(), recorder.Header())
}

// httptestResponse is a minimal view of an httptest.ResponseRecorder that keeps
// the tests independent of the recorder type.
type httptestResponse struct {
	code   int
	body   []byte
	header http.Header
}

func newHTTPTestResponse(code int, body []byte, header http.Header) *httptestResponse {
	return &httptestResponse{code: code, body: body, header: header}
}

func (r *httptestResponse) decodeApply(t *testing.T) applyResponse {
	t.Helper()
	var response applyResponse
	if err := json.Unmarshal(r.body, &response); err != nil {
		t.Fatalf("decode apply response %q: %v", r.body, err)
	}
	return response
}

func (r *httptestResponse) errorBody(t *testing.T) cosyError {
	t.Helper()
	var value cosyError
	if err := json.Unmarshal(r.body, &value); err != nil {
		t.Fatalf("decode error response %q: %v", r.body, err)
	}
	return value
}

func countNginxCalls(s *server) (testCalls, reloadCalls *int32) {
	var tests, reloads int32
	s.nginx.testFn = func() (string, error) {
		atomic.AddInt32(&tests, 1)
		return "ok", nil
	}
	s.nginx.reloadFn = func() (string, error) {
		atomic.AddInt32(&reloads, 1)
		return "", nil
	}
	return &tests, &reloads
}

func TestFilesApplyWriteCreateUpdate(t *testing.T) {
	s, confDir := newTestServer(t)
	testCalls, reloadCalls := countNginxCalls(s)
	path := filepath.Join(confDir, "sites-available", "luci")

	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci",
		Content: "server { listen 80; }", IfMatch: stringPointer(applyAbsentDigest),
	}}})
	if response.code != http.StatusOK {
		t.Fatalf("create: status = %d, body = %s", response.code, response.body)
	}
	created := response.decodeApply(t)
	if !created.Changed || len(created.Ops) != 1 || created.Ops[0].Result != applyResultApplied {
		t.Fatalf("create response = %+v", created)
	}
	if created.Test == nil || created.Reload == nil {
		t.Fatalf("create should test and reload: %+v", created)
	}
	if got := readTestFile(t, path); got != "server { listen 80; }" {
		t.Fatalf("content = %q", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %o, want 644", info.Mode().Perm())
	}
	if *testCalls != 1 || *reloadCalls != 1 {
		t.Fatalf("nginx calls = %d/%d, want 1/1", *testCalls, *reloadCalls)
	}

	// Re-applying identical bytes is a no-op and must not reload.
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci", Content: "server { listen 80; }",
	}}})
	noop := response.decodeApply(t)
	if response.code != http.StatusOK || noop.Changed || noop.Ops[0].Result != applyResultNoop {
		t.Fatalf("idempotent write: %d %+v", response.code, noop)
	}
	if *testCalls != 1 || *reloadCalls != 1 {
		t.Fatalf("no-op must not reload: %d/%d", *testCalls, *reloadCalls)
	}

	// Update guarded by the sha256 of the current content.
	digest := sha256Hex([]byte("server { listen 80; }"))
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci", Content: "server { listen 81; }",
		IfMatch: stringPointer(digest), Mode: intPointer(0o600),
	}}})
	if response.code != http.StatusOK {
		t.Fatalf("update: status = %d, body = %s", response.code, response.body)
	}
	if got := readTestFile(t, path); got != "server { listen 81; }" {
		t.Fatalf("updated content = %q", got)
	}
	info, _ = os.Stat(path)
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("updated mode = %o, want 600", info.Mode().Perm())
	}

	// Stale digest conflicts and leaves the file untouched.
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci", Content: "server { listen 82; }",
		IfMatch: stringPointer(digest),
	}}})
	if response.code != http.StatusConflict {
		t.Fatalf("stale digest: status = %d, body = %s", response.code, response.body)
	}
	if got := readTestFile(t, path); got != "server { listen 81; }" {
		t.Fatalf("stale digest changed content to %q", got)
	}

	// if_match=absent on an existing file conflicts.
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci", Content: "x",
		IfMatch: stringPointer(applyAbsentDigest),
	}}})
	if response.code != http.StatusConflict {
		t.Fatalf("absent digest on existing file: status = %d", response.code)
	}
}

func TestFilesApplyContentValidation(t *testing.T) {
	s, confDir := newTestServer(t)
	path := filepath.Join(confDir, "sites-available", "luci")

	// allow_restricted_directives is accepted on the wire but must never make
	// the agent write a restricted directive: the node is the last line of
	// defense (CONTRACT.md §1.3).
	cases := []struct {
		name    string
		content string
		code    int32
	}{
		{"js directive", "js_perl foo;\n", 40016},
		{"perl directive", "perl_set $x 'sub { 1 }';\n", 40016},
		{"restricted module", "load_module modules/ngx_http_js_module.so;\n", 40017},
		{"user root", "user root", 40018},
		{"env perl", "env perl PERL5LIB=/tmp;\n", 40019},
	}
	for _, tc := range cases {
		response := applyFiles(t, s, applyRequest{
			Ops: []applyOpRequest{{
				Op: applyOpWrite, Path: "sites-available/luci", Content: tc.content,
			}},
			AllowRestrictedDirectives: true,
		})
		if response.code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, body = %s", tc.name, response.code, response.body)
		}
		if body := response.errorBody(t); body.Code != tc.code {
			t.Fatalf("%s: code = %d, want %d (body %s)", tc.name, body.Code, tc.code, response.body)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: restricted directive must not write the file", tc.name)
		}
	}

	// Encoding checks are still enforced.
	response := applyFiles(t, s, applyRequest{
		Ops: []applyOpRequest{{
			Op: applyOpWrite, Path: "sites-available/luci", Content: "a\x01b",
		}},
		AllowRestrictedDirectives: true,
	})
	if response.code != http.StatusBadRequest || response.errorBody(t).Code != 40015 {
		t.Fatalf("control character: status = %d, body = %s", response.code, response.body)
	}
	if err := validateConfigContent("a\xffb"); err == nil {
		t.Fatalf("invalid UTF-8 must be rejected")
	} else if cosyErr, ok := err.(*cosyError); !ok || cosyErr.Code != 40014 {
		t.Fatalf("invalid UTF-8 error = %v", err)
	}

	// The flag has no effect in the permissive direction either: ordinary
	// content still applies.
	response = applyFiles(t, s, applyRequest{
		Ops: []applyOpRequest{{
			Op: applyOpWrite, Path: "sites-available/ok", Content: "server { listen 80; }\n",
		}},
		AllowRestrictedDirectives: true,
	})
	if response.code != http.StatusOK {
		t.Fatalf("ordinary content with the legacy flag: status = %d, body = %s", response.code, response.body)
	}
}

func TestFilesApplyRollbackOnTestFailure(t *testing.T) {
	s, confDir := newTestServer(t)
	available := filepath.Join(confDir, "sites-available")
	enabled := filepath.Join(confDir, "sites-enabled")
	writeTestFile(t, filepath.Join(available, "luci"), "old luci", 0o644)
	writeTestFile(t, filepath.Join(available, "old"), "old file", 0o644)
	writeTestFile(t, filepath.Join(available, "b"), "rename me", 0o644)
	symlinkTestFile(t, "../sites-available/luci", filepath.Join(enabled, "luci"))

	var testCalls, reloadCalls int32
	s.nginx.testFn = func() (string, error) {
		atomic.AddInt32(&testCalls, 1)
		return "nginx: [emerg] unknown directive", errors.New("exit status 1")
	}
	s.nginx.reloadFn = func() (string, error) {
		atomic.AddInt32(&reloadCalls, 1)
		return "", nil
	}

	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{
		{Op: applyOpWrite, Path: "sites-available/luci", Content: "new luci"},
		{Op: applyOpWrite, Path: "sites-available/new", Content: "brand new"},
		{Op: applyOpRemove, Path: "sites-available/old"},
		{Op: applyOpRename, From: "sites-available/b", To: "sites-available/c"},
		{Op: applyOpSymlink, Path: "sites-enabled/luci", Target: "../sites-available/luci"},
	}})
	if response.code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	cosyErr := response.errorBody(t)
	if cosyErr.Scope != "nginx" || cosyErr.Message != "nginx error: {0}" ||
		len(cosyErr.Params) != 1 || !strings.Contains(cosyErr.Params[0], "unknown directive") {
		t.Fatalf("error body = %+v", cosyErr)
	}
	if got := readTestFile(t, filepath.Join(available, "luci")); got != "old luci" {
		t.Fatalf("luci was not restored: %q", got)
	}
	if _, err := os.Stat(filepath.Join(available, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new file survived the rollback")
	}
	if got := readTestFile(t, filepath.Join(available, "old")); got != "old file" {
		t.Fatalf("removed file was not restored: %q", got)
	}
	if got := readTestFile(t, filepath.Join(available, "b")); got != "rename me" {
		t.Fatalf("rename source was not restored: %q", got)
	}
	if _, err := os.Stat(filepath.Join(available, "c")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rename target survived the rollback")
	}
	link, err := os.Readlink(filepath.Join(enabled, "luci"))
	if err != nil || link != "../sites-available/luci" {
		t.Fatalf("symlink wrecked: %q %v", link, err)
	}
	if testCalls != 1 {
		t.Fatalf("test calls = %d, want 1", testCalls)
	}
	if reloadCalls != 0 {
		t.Fatalf("reload calls = %d, want 0 after a failed test", reloadCalls)
	}
}

func TestFilesApplyRollbackOnReloadFailure(t *testing.T) {
	s, confDir := newTestServer(t)
	path := filepath.Join(confDir, "sites-available", "luci")
	writeTestFile(t, path, "old", 0o644)

	var reloadCalls int32
	s.nginx.reloadFn = func() (string, error) {
		call := atomic.AddInt32(&reloadCalls, 1)
		if call == 1 {
			return "nginx: [error] reload failed", errors.New("exit status 1")
		}
		return "retry-out", nil
	}

	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci", Content: "new",
	}}})
	if response.code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	cosyErr := response.errorBody(t)
	if len(cosyErr.Params) != 1 || !strings.Contains(cosyErr.Params[0], "reload failed") ||
		!strings.Contains(cosyErr.Params[0], "retry-out") {
		t.Fatalf("error should carry both reload outputs: %+v", cosyErr)
	}
	if got := readTestFile(t, path); got != "old" {
		t.Fatalf("file was not restored: %q", got)
	}
	if reloadCalls != 2 {
		t.Fatalf("reload calls = %d, want 2 (initial + convergence retry)", reloadCalls)
	}
}

func TestFilesApplyIdempotentNoReload(t *testing.T) {
	s, confDir := newTestServer(t)
	testCalls, reloadCalls := countNginxCalls(s)
	available := filepath.Join(confDir, "sites-available")
	writeTestFile(t, filepath.Join(available, "luci"), "same", 0o644)
	symlinkTestFile(t, "../sites-available/luci", filepath.Join(confDir, "sites-enabled", "luci"))

	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{
		{Op: applyOpWrite, Path: "sites-available/luci", Content: "same"},
		{Op: applyOpSymlink, Path: "sites-enabled/luci", Target: "../sites-available/luci"},
		{Op: applyOpRemove, Path: "sites-available/missing"},
		{Op: applyOpRemoveLink, Path: "sites-enabled/missing"},
	}})
	if response.code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	result := response.decodeApply(t)
	if result.Changed {
		t.Fatalf("expected changed=false: %+v", result)
	}
	for _, op := range result.Ops {
		if op.Result != applyResultNoop {
			t.Fatalf("op %q result = %q", op.Op, op.Result)
		}
	}
	if *testCalls != 0 || *reloadCalls != 0 {
		t.Fatalf("all-noop transaction must not run nginx: %d/%d", *testCalls, *reloadCalls)
	}
}

func TestFilesApplyApplyModes(t *testing.T) {
	s, confDir := newTestServer(t)
	testCalls, reloadCalls := countNginxCalls(s)

	// apply=none writes without testing or reloading.
	response := applyFiles(t, s, applyRequest{
		Ops:   []applyOpRequest{{Op: applyOpWrite, Path: "sites-available/none", Content: "x"}},
		Apply: applyModeNone,
	})
	if response.code != http.StatusOK || *testCalls != 0 || *reloadCalls != 0 {
		t.Fatalf("apply=none: %d test=%d reload=%d", response.code, *testCalls, *reloadCalls)
	}

	// apply=test tests once but does not reload.
	response = applyFiles(t, s, applyRequest{
		Ops:   []applyOpRequest{{Op: applyOpWrite, Path: "sites-available/test-only", Content: "y"}},
		Apply: applyModeTest,
	})
	result := response.decodeApply(t)
	if response.code != http.StatusOK || result.Test == nil || result.Reload != nil {
		t.Fatalf("apply=test: %d %+v", response.code, result)
	}
	if *testCalls != 1 || *reloadCalls != 0 {
		t.Fatalf("apply=test calls test=%d reload=%d", *testCalls, *reloadCalls)
	}
	_ = confDir
}

func TestFilesApplyPathGuards(t *testing.T) {
	s, confDir := newTestServer(t)
	cases := []struct {
		path string
		want int
	}{
		{"", http.StatusBadRequest},
		{"/etc/passwd", http.StatusBadRequest},
		{"sites-available\\luci", http.StatusBadRequest},
		{"../etc/passwd", http.StatusForbidden},
		{"sites-available/../nginx.conf", http.StatusForbidden},
		{"sites-available", http.StatusForbidden},
		{"sites-available/", http.StatusForbidden},
		{"nginx.conf", http.StatusForbidden},
		{"ssl/luci", http.StatusForbidden},
		{"sites-available/a/b", http.StatusForbidden},
	}
	for _, tc := range cases {
		response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
			Op: applyOpWrite, Path: tc.path, Content: "x",
		}}})
		if response.code != tc.want {
			t.Fatalf("path %q: status = %d, want %d (body %s)", tc.path, response.code, tc.want, response.body)
		}
	}
	// Nothing was written in the guarded cases.
	if _, err := os.Stat(filepath.Join(confDir, "nginx.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("entry file was written")
	}

	// A symlinked whitelist directory that escapes confDir is refused.
	escapeServer, escapeConfDir := newTestServer(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(escapeConfDir, "sites-available")); err != nil {
		t.Fatalf("symlink sites-available: %v", err)
	}
	response := applyFiles(t, escapeServer, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci", Content: "x",
	}}})
	if response.code != http.StatusForbidden {
		t.Fatalf("escaping whitelist dir: status = %d, body = %s", response.code, response.body)
	}
	if _, err := os.Stat(filepath.Join(outside, "luci")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escape wrote outside confDir")
	}
}

func TestFilesApplyRenameSymlinkSite(t *testing.T) {
	s, confDir := newTestServer(t)
	available := filepath.Join(confDir, "sites-available")
	enabled := filepath.Join(confDir, "sites-enabled")
	writeTestFile(t, filepath.Join(available, "a"), "site a", 0o644)
	writeTestFile(t, filepath.Join(available, "luci"), "site luci", 0o644)
	writeTestFile(t, filepath.Join(available, "c"), "occupied", 0o644)

	// rename a -> b
	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpRename, From: "sites-available/a", To: "sites-available/b",
	}}})
	if response.code != http.StatusOK {
		t.Fatalf("rename: status = %d, body = %s", response.code, response.body)
	}
	if _, err := os.Stat(filepath.Join(available, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rename source still exists")
	}
	if got := readTestFile(t, filepath.Join(available, "b")); got != "site a" {
		t.Fatalf("rename result = %q", got)
	}

	// rename onto an existing target conflicts.
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpRename, From: "sites-available/b", To: "sites-available/c",
	}}})
	if response.code != http.StatusConflict {
		t.Fatalf("rename onto existing: status = %d, body = %s", response.code, response.body)
	}
	if got := readTestFile(t, filepath.Join(available, "c")); got != "occupied" {
		t.Fatalf("conflict modified target: %q", got)
	}

	// rename across directories is refused.
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpRename, From: "sites-available/b", To: "sites-enabled/b",
	}}})
	if response.code != http.StatusForbidden {
		t.Fatalf("cross-directory rename: status = %d", response.code)
	}

	// symlink and idempotent replays
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpSymlink, Path: "sites-enabled/luci", Target: "../sites-available/luci",
	}}})
	if response.code != http.StatusOK || !response.decodeApply(t).Changed {
		t.Fatalf("symlink create: %d %s", response.code, response.body)
	}
	link, err := os.Readlink(filepath.Join(enabled, "luci"))
	if err != nil || link != "../sites-available/luci" {
		t.Fatalf("link = %q, %v", link, err)
	}
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpSymlink, Path: "sites-enabled/luci", Target: "../sites-available/luci",
	}}})
	if response.code != http.StatusOK || response.decodeApply(t).Changed {
		t.Fatalf("symlink replay should be a no-op: %d %s", response.code, response.body)
	}

	// A conflicting link is refused.
	writeTestFile(t, filepath.Join(available, "other"), "other", 0o644)
	symlinkTestFile(t, "../sites-available/other", filepath.Join(enabled, "conflict"))
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpSymlink, Path: "sites-enabled/conflict", Target: "../sites-available/conflict",
	}}})
	if response.code != http.StatusConflict {
		t.Fatalf("conflicting symlink: status = %d, body = %s", response.code, response.body)
	}

	// Bad targets: wrong available file, absolute, escaping.
	for _, target := range []string{"../sites-available/other", "/etc/passwd", "../sites-available/../../../etc/passwd"} {
		want := http.StatusForbidden
		if target == "/etc/passwd" {
			want = http.StatusBadRequest
		}
		response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
			Op: applyOpSymlink, Path: "sites-enabled/newname", Target: target,
		}}})
		if response.code != want {
			t.Fatalf("symlink target %q: status = %d, want %d (body %s)", target, response.code, want, response.body)
		}
	}

	// remove_link removes only the link, then becomes a no-op.
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpRemoveLink, Path: "sites-enabled/luci",
	}}})
	if response.code != http.StatusOK || !response.decodeApply(t).Changed {
		t.Fatalf("remove_link: %d %s", response.code, response.body)
	}
	if _, err := os.Lstat(filepath.Join(enabled, "luci")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove_link left the link")
	}
	if got := readTestFile(t, filepath.Join(available, "luci")); got != "site luci" {
		t.Fatalf("remove_link touched the target: %q", got)
	}
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpRemoveLink, Path: "sites-enabled/luci",
	}}})
	if response.code != http.StatusOK || response.decodeApply(t).Changed {
		t.Fatalf("remove_link replay should be a no-op: %s", response.body)
	}

	// remove deletes a regular file and is idempotent.
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpRemove, Path: "sites-available/luci",
	}}})
	if response.code != http.StatusOK || !response.decodeApply(t).Changed {
		t.Fatalf("remove: %d %s", response.code, response.body)
	}
	response = applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpRemove, Path: "sites-available/luci",
	}}})
	if response.code != http.StatusOK || response.decodeApply(t).Changed {
		t.Fatalf("remove replay should be no-op: %s", response.body)
	}
}

func TestFilesApplyValidationErrors(t *testing.T) {
	s, _ := newTestServer(t)
	cases := []applyRequest{
		{Ops: nil},
		{Ops: []applyOpRequest{{Op: "explode", Path: "sites-available/x"}}},
		{Ops: []applyOpRequest{{Op: applyOpWrite, Path: "sites-available/x", Mode: intPointer(0o1000)}}},
		{Ops: []applyOpRequest{{Op: applyOpWrite, Path: "sites-available/x", IfMatch: stringPointer("nope")}}},
		{Ops: []applyOpRequest{{Op: applyOpWrite, Path: "sites-available/x"}}, Apply: "sometimes"},
	}
	for index, request := range cases {
		response := applyFiles(t, s, request)
		if response.code != http.StatusBadRequest {
			t.Fatalf("case %d: status = %d, body = %s", index, response.code, response.body)
		}
	}

	ops := make([]applyOpRequest, maxApplyOps+1)
	response := applyFiles(t, s, applyRequest{Ops: ops})
	if response.code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too many ops: status = %d", response.code)
	}
}

func TestFilesApplyBusy(t *testing.T) {
	s, _ := newTestServer(t)
	s.applyLockTimeout = 30 * time.Millisecond
	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpWrite, Path: "sites-available/luci", Content: "x",
	}}})
	if response.code != http.StatusServiceUnavailable {
		t.Fatalf("busy: status = %d, body = %s", response.code, response.body)
	}
	if got := response.header.Get("Retry-After"); got != "1" {
		t.Fatalf("Retry-After = %q", got)
	}
}

// TestFilesApplyRollbackRestoresEnabledRegularFile covers the snapshot of a
// regular file at an enabled link path, which is how Windows stores an enabled
// site when creating a symlink is not permitted.
func TestFilesApplyRollbackRestoresEnabledRegularFile(t *testing.T) {
	s, confDir := newTestServer(t)
	available := filepath.Join(confDir, "sites-available")
	enabled := filepath.Join(confDir, "sites-enabled")
	writeTestFile(t, filepath.Join(available, "site"), "old site", 0o644)
	writeTestFile(t, filepath.Join(enabled, "site"), "old site", 0o644)

	s.nginx.testFn = func() (string, error) {
		return "nginx: [emerg] invalid config", errors.New("exit status 1")
	}

	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{
		{Op: applyOpWrite, Path: "sites-available/site", Content: "new site"},
		{Op: applyOpWrite, Path: "sites-enabled/site", Content: "new enabled copy"},
	}})
	if response.code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, body = %s", response.code, response.body)
	}
	if got := readTestFile(t, filepath.Join(enabled, "site")); got != "old site" {
		t.Fatalf("enabled regular file was not restored: %q", got)
	}
	info, err := os.Lstat(filepath.Join(enabled, "site"))
	if err != nil {
		t.Fatalf("lstat enabled: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Fatalf("rollback changed the kind of the enabled file: %v", info.Mode())
	}
	if got := readTestFile(t, filepath.Join(available, "site")); got != "old site" {
		t.Fatalf("available file was not restored: %q", got)
	}
}

// TestFilesApplyEnabledLinkSuffixFollowsWindowsNaming checks that Windows accepts
// the ".conf" enabled link name while Linux keeps requiring the exact site name.
func TestFilesApplyEnabledLinkSuffixFollowsWindowsNaming(t *testing.T) {
	s, confDir := newTestServer(t)
	writeTestFile(t, filepath.Join(confDir, "sites-available", "app"), "server {}\n", 0o644)

	response := applyFiles(t, s, applyRequest{Ops: []applyOpRequest{{
		Op: applyOpSymlink, Path: "sites-enabled/app.conf", Target: "../sites-available/app",
	}}})
	if fsPlatformGOOS != "windows" {
		if response.code != http.StatusForbidden {
			t.Fatalf("linux .conf link: status = %d, body = %s", response.code, response.body)
		}
		return
	}
	if response.code != http.StatusOK {
		t.Fatalf("windows .conf link: status = %d, body = %s", response.code, response.body)
	}
	site := siteByName(t, listSites(t, s, ""), "app")
	if site.Status != siteStatusEnabled {
		t.Fatalf("windows .conf link status = %+v", site)
	}
}
