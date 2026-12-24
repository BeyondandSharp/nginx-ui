package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type nginxLogListTestResponse struct {
	Data      []*nginxLogEntry    `json:"data"`
	Summary   nginxLogListSummary `json:"summary"`
	Truncated bool                `json:"truncated"`
}

func encodeLogPathParam(path string) string {
	return encodedLogPathPrefix + base64.RawURLEncoding.EncodeToString([]byte(path))
}

func appendTestFile(t *testing.T, path, content string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if _, err := file.WriteString(content); err != nil {
		_ = file.Close()
		t.Fatalf("append %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}

func listNginxLogs(t *testing.T, s *server, query string) nginxLogListTestResponse {
	t.Helper()
	recorder := doHandler(s.handleNginxLogList, http.MethodGet, "/api/nginx_logs?"+query, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/nginx_logs?%s = %d: %s", query, recorder.Code, recorder.Body.String())
	}
	var body nginxLogListTestResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode log list: %v", err)
	}
	return body
}

func logListPaths(body nginxLogListTestResponse) []string {
	paths := make([]string, 0, len(body.Data))
	for _, entry := range body.Data {
		paths = append(paths, entry.Path)
	}
	return paths
}

func logListByName(body nginxLogListTestResponse) map[string]*nginxLogEntry {
	entries := make(map[string]*nginxLogEntry, len(body.Data))
	for _, entry := range body.Data {
		entries[entry.Name] = entry
	}
	return entries
}

// TestNginxLogListWhitelist covers discovery, classification, filters and the
// b64_ path filter of GET /api/nginx_logs (design §3.2.1/§3.3).
func TestNginxLogListWhitelist(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	writeTestFile(t, filepath.Join(logsDir, "access.log"), "access\n", 0o644)
	writeTestFile(t, filepath.Join(logsDir, "error.log"), "error\n", 0o644)
	writeTestFile(t, filepath.Join(logsDir, "site.log"), "site\n", 0o644)
	writeTestFile(t, filepath.Join(logsDir, "sub", "nested.log"), "nested\n", 0o644)
	writeTestFile(t, filepath.Join(logsDir, "access.log.1.gz"), "compressed\n", 0o644)
	writeTestFile(t, filepath.Join(logsDir, "a", "b", "deep.log"), "deep\n", 0o644)

	outsideDir := t.TempDir()
	writeTestFile(t, filepath.Join(outsideDir, "external.log"), "external\n", 0o644)
	symlinkTestFile(t, filepath.Join(outsideDir, "external.log"), filepath.Join(logsDir, "escape.log"))

	extraDir := t.TempDir()
	writeTestFile(t, filepath.Join(extraDir, "custom.log"), "custom\n", 0o644)
	s.cfg.NginxLogDirWhiteList = []string{extraDir}

	body := listNginxLogs(t, s, "")
	paths := logListPaths(body)
	found := make(map[string]bool, len(paths))
	for _, path := range paths {
		found[path] = true
	}

	for _, want := range []string{
		filepath.Join(logsDir, "access.log"),
		filepath.Join(logsDir, "error.log"),
		filepath.Join(logsDir, "site.log"),
		filepath.Join(logsDir, "sub", "nested.log"),
		filepath.Join(extraDir, "custom.log"),
	} {
		if !found[want] {
			t.Fatalf("missing %s in %v", want, paths)
		}
	}
	for _, unwanted := range []string{
		filepath.Join(logsDir, "access.log.1.gz"),    // compressed is skipped
		filepath.Join(logsDir, "a", "b", "deep.log"), // depth > 2 is not scanned
		filepath.Join(logsDir, "escape.log"),         // symlink escape is refused
		filepath.Join(outsideDir, "external.log"),    // outside every whitelist
	} {
		if found[unwanted] {
			t.Fatalf("unexpected %s in %v", unwanted, paths)
		}
	}

	byName := logListByName(body)
	if entry := byName["error.log"]; entry == nil || entry.Type != "error" {
		t.Fatalf("error.log type = %+v", entry)
	}
	if entry := byName["site.log"]; entry == nil || entry.Type != "access" {
		t.Fatalf("site.log type = %+v", entry)
	}
	for _, entry := range body.Data {
		if entry.IndexStatus != "not_indexed" {
			t.Fatalf("%s index_status = %q, want not_indexed", entry.Path, entry.IndexStatus)
		}
		if entry.ConfigFile != "" {
			t.Fatalf("%s config_file = %q, want empty", entry.Path, entry.ConfigFile)
		}
		if entry.IsCompressed {
			t.Fatalf("%s is_compressed = true", entry.Path)
		}
	}
	if body.Summary.TotalFiles != len(body.Data) {
		t.Fatalf("summary.total_files = %d, want %d", body.Summary.TotalFiles, len(body.Data))
	}
	if body.Summary.IndexedFiles != 0 || body.Summary.IndexingFiles != 0 || body.Summary.DocumentCount != 0 {
		t.Fatalf("summary = %+v, want all counters zero", body.Summary)
	}

	// type filter
	errorsOnly := listNginxLogs(t, s, "type=error")
	for _, entry := range errorsOnly.Data {
		if entry.Type != "error" {
			t.Fatalf("type=error returned %s (%s)", entry.Path, entry.Type)
		}
	}
	if len(errorsOnly.Data) != 1 || errorsOnly.Data[0].Name != "error.log" {
		t.Fatalf("type=error = %v", logListPaths(errorsOnly))
	}

	// name filter
	named := listNginxLogs(t, s, "name=nested")
	if len(named.Data) != 1 || named.Data[0].Name != "nested.log" {
		t.Fatalf("name=nested = %v", logListPaths(named))
	}

	// path filter, both plain and b64_ encoded
	plain := listNginxLogs(t, s, "path="+string(filepath.Separator)+"sub"+string(filepath.Separator))
	if len(plain.Data) != 1 || plain.Data[0].Name != "nested.log" {
		t.Fatalf("plain path filter = %v", logListPaths(plain))
	}
	encoded := listNginxLogs(t, s, "path="+encodeLogPathParam(filepath.Join(logsDir, "sub")))
	if len(encoded.Data) != 1 || encoded.Data[0].Name != "nested.log" {
		t.Fatalf("b64 path filter = %v", logListPaths(encoded))
	}
}

// TestNginxLogListSortOrder pins the list ordering to the controller's
// comparator (internal/nginx_log.SortWithIndex), including its direction.
func TestNginxLogListSortOrder(t *testing.T) {
	newEntries := func() []*nginxLogEntry {
		return []*nginxLogEntry{
			{Name: "b.log", Type: "error"},
			{Name: "a.log", Type: "access"},
			{Name: "c.log", Type: "access"},
		}
	}
	names := func(entries []*nginxLogEntry) []string {
		out := make([]string, 0, len(entries))
		for _, entry := range entries {
			out = append(out, entry.Name)
		}
		return out
	}

	entries := newEntries()
	sortNginxLogEntries(entries, "name", "desc")
	if got, want := names(entries), []string{"a.log", "b.log", "c.log"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sort_by=name&order=desc = %v, want %v", got, want)
	}

	entries = newEntries()
	sortNginxLogEntries(entries, "name", "asc")
	if got, want := names(entries), []string{"c.log", "b.log", "a.log"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("sort_by=name&order=asc = %v, want %v", got, want)
	}

	entries = newEntries()
	sortNginxLogEntries(entries, "type", "desc")
	if got := entries[0].Type; got != "access" {
		t.Fatalf("sort_by=type&order=desc first type = %q, want access", got)
	}
	entries = newEntries()
	sortNginxLogEntries(entries, "type", "asc")
	if got := entries[0].Type; got != "error" {
		t.Fatalf("sort_by=type&order=asc first type = %q, want error", got)
	}
}

// TestNginxLogListLimit checks the 2000 file cap and its truncation marker.
func TestNginxLogListLimit(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for i := 0; i < nginxLogMaxFiles+1; i++ {
		path := filepath.Join(logsDir, fmt.Sprintf("log-%04d.log", i))
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	body := listNginxLogs(t, s, "")
	if len(body.Data) != nginxLogMaxFiles {
		t.Fatalf("list returned %d entries, want the %d cap", len(body.Data), nginxLogMaxFiles)
	}
	if !body.Truncated {
		t.Fatalf("truncated = false, want true when more files exist")
	}
}

func TestIsNginxPIDFile(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		pidPath string
		want    bool
	}{
		{
			name:    "reported unix pid path",
			path:    "/var/log/nginx/nginx.pid",
			pidPath: "/var/log/nginx/nginx.pid",
			want:    true,
		},
		{
			name:    "reported path differs",
			path:    "/var/log/nginx/nginx.pid",
			pidPath: "/run/nginx.pid",
			want:    false,
		},
		{
			name:    "reported path is another file",
			path:    "/var/log/nginx/access.log",
			pidPath: "/var/log/nginx/nginx.pid",
			want:    false,
		},
		{
			name: "fallback unix name",
			path: "/var/log/nginx/nginx.pid",
			want: true,
		},
		{
			name: "fallback windows name",
			path: `C:\nginx\logs\nginx.pid`,
			want: true,
		},
		{
			name: "fallback case-insensitive name",
			path: `C:\nginx\logs\NGINX.PID`,
			want: true,
		},
		{
			name: "fallback normal log",
			path: "/var/log/nginx/access.log",
			want: false,
		},
		{
			name:    "reported windows pid path",
			path:    `C:\nginx\logs\nginx.pid`,
			pidPath: `C:\nginx\logs\nginx.pid`,
			want:    true,
		},
		{
			name:    "reported windows path folds separators and case",
			path:    `c:/nginx/logs/nginx.pid`,
			pidPath: `C:\Nginx\Logs\nginx.pid`,
			want:    true,
		},
		{
			name:    "reported windows path elsewhere",
			path:    `C:\nginx\logs\nginx.pid`,
			pidPath: `C:\nginx\pid\nginx.pid`,
			want:    false,
		},
		{
			name:    "reported unix path stays case-sensitive",
			path:    "/var/log/nginx/NGINX.PID",
			pidPath: "/var/log/nginx/nginx.pid",
			want:    false,
		},
		{
			name: "empty path",
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isNginxPIDFile(tc.path, tc.pidPath); got != tc.want {
				t.Fatalf("isNginxPIDFile(%q, %q) = %v, want %v", tc.path, tc.pidPath, got, tc.want)
			}
		})
	}
}

func TestNginxLogListExcludesPIDFile(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	writeTestFile(t, filepath.Join(logsDir, "access.log"), "access\n", 0o644)
	pidFile := filepath.Join(logsDir, "nginx.pid")
	writeTestFile(t, pidFile, "12345\n", 0o644)
	s.cfg.NginxPIDPath = pidFile

	body := listNginxLogs(t, s, "")
	byName := logListByName(body)
	if byName["access.log"] == nil {
		t.Fatalf("access.log missing from %v", logListPaths(body))
	}
	if byName["nginx.pid"] != nil {
		t.Fatalf("nginx PID file must not be listed: %v", logListPaths(body))
	}
}

func pageLog(t *testing.T, s *server, query string, control nginxLogControl) nginxLogPageResponse {
	t.Helper()
	recorder := doHandler(s.handleNginxLogPage, http.MethodPost, "/api/nginx_log/page?"+query, control)
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST /api/nginx_log/page?%s = %d: %s", query, recorder.Code, recorder.Body.String())
	}
	var body nginxLogPageResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode page: %v", err)
	}
	return body
}

// TestNginxLogPageBounds covers page<0, page=0 (last page), exact/remainder
// sizes, empty files and EOF-past-last-page behaviour.
func TestNginxLogPageBounds(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	accessLog := filepath.Join(logsDir, "access.log")

	// Two full pages plus a short tail.
	content := strings.Repeat("A", nginxLogPageSize) +
		strings.Repeat("B", nginxLogPageSize) +
		strings.Repeat("C", 100)
	writeTestFile(t, accessLog, content, 0o644)

	control := nginxLogControl{Type: "access", Path: accessLog}

	first := pageLog(t, s, "page=1", control)
	if first.Page != 1 || !strings.HasPrefix(first.Content, "A") || len(first.Content) != nginxLogPageSize {
		t.Fatalf("page=1: page=%d len=%d prefix=%q", first.Page, len(first.Content), first.Content[:1])
	}
	second := pageLog(t, s, "page=2", control)
	if second.Page != 2 || !strings.HasPrefix(second.Content, "B") || len(second.Content) != nginxLogPageSize {
		t.Fatalf("page=2: page=%d len=%d", second.Page, len(second.Content))
	}
	last := pageLog(t, s, "page=0", control)
	if last.Page != 3 || last.Content != strings.Repeat("C", 100) {
		t.Fatalf("page=0: page=%d len=%d", last.Page, len(last.Content))
	}
	negative := pageLog(t, s, "page=-7", control)
	if negative.Page != 3 || negative.Content != last.Content {
		t.Fatalf("page=-7: page=%d, want the last page 3", negative.Page)
	}
	if len(last.Content) > nginxLogPageSize || len(negative.Content) > nginxLogPageSize {
		t.Fatalf("page content exceeds %d bytes", nginxLogPageSize)
	}

	// Past the last page: the controller tolerates EOF and returns empty content.
	past := pageLog(t, s, "page=99", control)
	if past.Page != 99 || past.Content != "" {
		t.Fatalf("page=99: page=%d content=%q", past.Page, past.Content)
	}

	// Size exactly divisible by PageSize: page=0 is the second full page.
	exactLog := filepath.Join(logsDir, "exact.log")
	writeTestFile(t, exactLog, strings.Repeat("E", 2*nginxLogPageSize), 0o644)
	exact := pageLog(t, s, "page=0", nginxLogControl{Path: exactLog})
	if exact.Page != 2 || len(exact.Content) != nginxLogPageSize {
		t.Fatalf("exact page=0: page=%d len=%d", exact.Page, len(exact.Content))
	}

	// Empty file.
	emptyLog := filepath.Join(logsDir, "empty.log")
	writeTestFile(t, emptyLog, "", 0o644)
	empty := pageLog(t, s, "page=0", nginxLogControl{Path: emptyLog})
	if empty.Page != 1 || empty.Content != "" {
		t.Fatalf("empty page=0: page=%d content=%q", empty.Page, empty.Content)
	}

	// Type default resolution.
	typed := pageLog(t, s, "page=1", nginxLogControl{Type: "access"})
	if typed.Content != first.Content {
		t.Fatalf("type=access did not resolve the default access log")
	}
}

// TestNginxLogPageLargeSparseFile proves a page of a 100 MiB log reads only one
// chunk: a whole-file ReadFile would allocate over 100 MiB.
func TestNginxLogPageLargeSparseFile(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	largeLog := filepath.Join(logsDir, "large.log")
	const size = int64(100 << 20)
	file, err := os.Create(largeLog)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := file.Truncate(size); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	marker := bytes.Repeat([]byte("L"), nginxLogPageSize)
	if _, err := file.WriteAt(marker, size-int64(nginxLogPageSize)); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	page := pageLog(t, s, "page=0", nginxLogControl{Path: largeLog})
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	if page.Page != int64(size/nginxLogPageSize) {
		t.Fatalf("page = %d, want %d", page.Page, size/nginxLogPageSize)
	}
	if len(page.Content) != nginxLogPageSize || page.Content != string(marker) {
		t.Fatalf("last page content len = %d, want %d", len(page.Content), nginxLogPageSize)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 32<<20 {
		t.Fatalf("serving a page of a %d MiB file allocated %d bytes; the whole file must never be read", size>>20, allocated)
	}
}

func pageError(t *testing.T, s *server, query string, control nginxLogControl) nginxLogPageResponse {
	t.Helper()
	recorder := doHandler(s.handleNginxLogPage, http.MethodPost, "/api/nginx_log/page?"+query, control)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("POST /api/nginx_log/page?%s = %d, want 500: %s", query, recorder.Code, recorder.Body.String())
	}
	var body nginxLogPageResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode page error: %v", err)
	}
	if body.Error == nil || strings.TrimSpace(body.Error.Message) == "" {
		t.Fatalf("page error body = %s", recorder.Body.String())
	}
	return body
}

// TestNginxLogPageErrors covers the controller-compatible 500 error shape and
// the whitelist/not-found/not-regular distinctions.
func TestNginxLogPageErrors(t *testing.T) {
	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	writeTestFile(t, filepath.Join(logsDir, "access.log"), "access\n", 0o644)

	// Missing file inside the whitelist.
	missing := pageError(t, s, "page=0", nginxLogControl{Path: filepath.Join(logsDir, "missing.log")})
	if missing.Error == nil || !strings.Contains(missing.Error.Message, "does not exist") {
		t.Fatalf("missing error = %#v", missing.Error)
	}
	if missing.Page != 0 || missing.Content != "" {
		t.Fatalf("missing page response = %+v", missing)
	}

	// Outside the whitelist (including a lexical traversal form).
	outside := filepath.Join(t.TempDir(), "outside.log")
	writeTestFile(t, outside, "outside\n", 0o644)
	refused := pageError(t, s, "page=0", nginxLogControl{Path: outside})
	if !strings.Contains(refused.Error.Message, "log directory whitelist") &&
		!strings.Contains(refused.Error.Message, "LogDirWhiteList") {
		t.Fatalf("outside error = %q", refused.Error.Message)
	}
	pageError(t, s, "page=0", nginxLogControl{Path: "/etc/../etc/passwd"})

	// Compressed logs are not readable through the raw views.
	compressed := filepath.Join(logsDir, "old.log.gz")
	writeTestFile(t, compressed, "compressed\n", 0o644)
	compressedError := pageError(t, s, "page=0", nginxLogControl{Path: compressed})
	if !strings.Contains(compressedError.Error.Message, "compressed") {
		t.Fatalf("compressed error = %q", compressedError.Error.Message)
	}

	// Directory is not a regular file.
	dirError := pageError(t, s, "page=0", nginxLogControl{Path: logsDir})
	if !strings.Contains(dirError.Error.Message, "not a regular file") {
		t.Fatalf("directory error = %q", dirError.Error.Message)
	}
	if dirError.Error.Args == nil || dirError.Error.Args["log_path"] != logsDir {
		t.Fatalf("directory error args = %#v", dirError.Error.Args)
	}

	// Default type with no configured path.
	empty, _ := newTestServer(t)
	empty.cfg.NginxAccessLogPath = ""
	empty.cfg.NginxErrorLogPath = ""
	empty.cfg.NginxSbinPath = filepath.Join(t.TempDir(), "missing-nginx")
	noAccess := pageError(t, empty, "page=0", nginxLogControl{Type: "access"})
	if !strings.Contains(noAccess.Error.Message, "access log") {
		t.Fatalf("no access log error = %q", noAccess.Error.Message)
	}
	noError := pageError(t, empty, "page=0", nginxLogControl{Type: "error"})
	if !strings.Contains(noError.Error.Message, "error log") {
		t.Fatalf("no error log error = %q", noError.Error.Message)
	}

	// A malformed body is rejected with the cosy validate shape.
	recorder := doHandler(s.handleNginxLogPage, http.MethodPost, "/api/nginx_log/page?page=0", "not an object")
	if recorder.Code != http.StatusNotAcceptable {
		t.Fatalf("malformed body = %d, want 406", recorder.Code)
	}
}

func writeClientTextFrame(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()
	header := []byte{0x81}
	length := len(payload)
	switch {
	case length < 126:
		header = append(header, byte(0x80|length))
	case length <= 0xFFFF:
		header = append(header, 0x80|126, byte(length>>8), byte(length))
	default:
		header = append(header, 0x80|127, 0, 0, 0, 0, 0, 0, 0, 0)
		binary.BigEndian.PutUint64(header[2:], uint64(length))
	}
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	header = append(header, mask[:]...)
	masked := make([]byte, length)
	for index := range payload {
		masked[index] = payload[index] ^ mask[index%4]
	}
	if _, err := conn.Write(append(header, masked...)); err != nil {
		t.Fatalf("write client frame: %v", err)
	}
}

func sendLogControl(t *testing.T, conn net.Conn, control nginxLogControl) {
	t.Helper()
	raw, err := json.Marshal(control)
	if err != nil {
		t.Fatalf("marshal control: %v", err)
	}
	writeClientTextFrame(t, conn, raw)
}

func readTailFrame(t *testing.T, conn net.Conn, reader *bufio.Reader) string {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	payload := readTestWSFrame(t, reader)
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear read deadline: %v", err)
	}
	return string(payload)
}

// TestNginxLogTailFrames covers the websocket tail: start at end of file, one
// text frame per line, switching logs and surviving truncation and rotation.
func TestNginxLogTailFrames(t *testing.T) {
	previousInterval := nginxLogTailPollInterval
	nginxLogTailPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { nginxLogTailPollInterval = previousInterval })

	s, confDir := newTestServer(t)
	logsDir := filepath.Join(confDir, "logs")
	accessLog := filepath.Join(logsDir, "access.log")
	errorLog := filepath.Join(logsDir, "error.log")
	writeTestFile(t, accessLog, "old-access-line\n", 0o644)
	writeTestFile(t, errorLog, "old-error-line\n", 0o644)

	httpServer := httptest.NewServer(http.HandlerFunc(s.handleNginxLogWebSocket))
	defer httpServer.Close()

	conn, reader := dialTestWebSocket(t, httpServer.URL)
	defer conn.Close()

	// The first frame must come from the appended line, not from the existing
	// content: the tail starts at the end of the file.
	sendLogControl(t, conn, nginxLogControl{Type: "access", Path: accessLog})
	time.Sleep(3 * nginxLogTailPollInterval)
	appendTestFile(t, accessLog, "first-line\n")
	if line := readTailFrame(t, conn, reader); line != "first-line" {
		t.Fatalf("first tail frame = %q", line)
	}

	// Switching logs closes the old file and tails the new one.
	sendLogControl(t, conn, nginxLogControl{Type: "error", Path: errorLog})
	time.Sleep(3 * nginxLogTailPollInterval)
	appendTestFile(t, errorLog, "error-line\n")
	if line := readTailFrame(t, conn, reader); line != "error-line" {
		t.Fatalf("switched tail frame = %q", line)
	}

	// Truncation: the file shrinks, the tail reopens it from the beginning.
	if err := os.Truncate(errorLog, 0); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	time.Sleep(5 * nginxLogTailPollInterval)
	appendTestFile(t, errorLog, "after-truncate\n")
	if line := readTailFrame(t, conn, reader); line != "after-truncate" {
		t.Fatalf("truncated tail frame = %q", line)
	}

	// Rotation: rename the file away and create a new one; the tail follows
	// the new inode from its first line.
	if err := os.Rename(errorLog, errorLog+".1"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	appendTestFile(t, errorLog, "after-rotation\n")
	time.Sleep(5 * nginxLogTailPollInterval)
	if line := readTailFrame(t, conn, reader); line != "after-rotation" {
		t.Fatalf("rotated tail frame = %q", line)
	}

	// Long lines are truncated to the frame limit rather than growing a frame
	// past the agent's websocket cap.
	longLine := strings.Repeat("Z", nginxLogTailLineLimit+1024)
	appendTestFile(t, errorLog, longLine+"\n")
	if line := readTailFrame(t, conn, reader); len(line) != nginxLogTailLineLimit {
		t.Fatalf("long line frame len = %d, want %d", len(line), nginxLogTailLineLimit)
	}

	// A control frame selecting a path outside the whitelist ends the stream
	// with an error text frame.
	sendLogControl(t, conn, nginxLogControl{Type: "access", Path: filepath.Join(t.TempDir(), "outside.log")})
	time.Sleep(5 * nginxLogTailPollInterval)
	if message := readTailFrame(t, conn, reader); !strings.Contains(message, "LogDirWhiteList") &&
		!strings.Contains(message, "log directory whitelist") {
		t.Fatalf("outside-path tail error = %q", message)
	}
}

// TestOpenLogFile covers the shared log opener used by the page and tail
// endpoints.
func TestOpenLogFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	writeTestFile(t, path, "line-1\nline-2\n", 0o644)

	file, err := openLogFile(path)
	if err != nil {
		t.Fatalf("openLogFile(%s): %v", path, err)
	}
	content, err := io.ReadAll(file)
	if err != nil {
		_ = file.Close()
		t.Fatalf("read %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
	if string(content) != "line-1\nline-2\n" {
		t.Fatalf("read = %q", content)
	}

	if _, err := openLogFile(filepath.Join(dir, "missing.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("openLogFile missing error = %v, want os.ErrNotExist", err)
	}
}

// TestOpenLogFileAllowsRotation pins the Windows sharing contract: an open log
// handle must not block nginx's rename or delete rotation, and the handle-based
// FileInfo must still identify the old file after the path is replaced.
func TestOpenLogFileAllowsRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")
	writeTestFile(t, path, "rotating\n", 0o644)

	file, err := openLogFile(path)
	if err != nil {
		t.Fatalf("openLogFile: %v", err)
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		t.Fatalf("stat open handle: %v", err)
	}
	same, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat while open: %v", err)
	}
	if !os.SameFile(info, same) {
		t.Fatalf("os.SameFile reported an unchanged file as rotated")
	}

	rotated := path + ".1"
	if err := os.Rename(path, rotated); err != nil {
		t.Fatalf("rename while open: %v (the handle must allow rotation)", err)
	}
	writeTestFile(t, path, "replacement\n", 0o644)
	replaced, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat replacement: %v", err)
	}
	if os.SameFile(info, replaced) {
		t.Fatalf("handle FileInfo still matches the replacement file after rotation")
	}

	if _, err := file.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("seek: %v", err)
	}
	content, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("read rotated handle: %v", err)
	}
	if string(content) != "rotating\n" {
		t.Fatalf("read rotated handle = %q", content)
	}
	if err := os.Remove(rotated); err != nil {
		t.Fatalf("remove while open: %v (the handle must allow deletion)", err)
	}
}
