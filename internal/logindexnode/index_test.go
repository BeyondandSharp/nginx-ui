package logindexnode

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeLog(t *testing.T, dir string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, "access.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, line := range lines {
		if _, err := file.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func openTestIndex(t *testing.T, logDir string) *Index {
	t.Helper()
	t.Setenv("NGINX_LOG_DIRS", logDir)
	t.Setenv("NGINX_ACCESS_LOG_PATH", filepath.Join(logDir, "access.log"))
	index, err := Open(filepath.Join(t.TempDir(), "index"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	return index
}

func TestParseLine(t *testing.T) {
	entry := ParseLine(`127.0.0.1 - - [10/Oct/2000:13:55:36 -0700] "GET /index.html HTTP/1.1" 200 2326 "http://example.com" "Mozilla/5.0 (X11; Linux x86_64) Chrome/120.0"`)
	if entry == nil {
		t.Fatal("expected entry")
	}
	if entry.IP != "127.0.0.1" || entry.Method != "GET" || entry.Path != "/index.html" {
		t.Fatalf("unexpected entry: %+v", entry)
	}
	if entry.Status != 200 || entry.BytesSent != 2326 {
		t.Fatalf("unexpected status/bytes: %+v", entry)
	}
	if entry.Browser != "Chrome" || entry.OS != "Linux" || entry.DeviceType != "Desktop" {
		t.Fatalf("unexpected user agent fields: %+v", entry)
	}
	if entry.Timestamp == 0 {
		t.Fatal("expected timestamp")
	}
}

func TestSearchAndPersistence(t *testing.T) {
	logDir := t.TempDir()
	writeLog(t, logDir,
		`10.0.0.1 - - [10/Oct/2000:13:55:36 -0700] "GET /a HTTP/1.1" 200 100 "-" "curl/8.0"`,
		`10.0.0.2 - - [10/Oct/2000:13:56:36 -0700] "POST /b HTTP/1.1" 500 200 "-" "Mozilla/5.0 (Windows NT 10.0) Firefox/120.0"`,
	)
	index := openTestIndex(t, logDir)
	if _, err := index.Search(SearchRequest{Limit: 10}); err != nil {
		t.Fatal(err)
	}
	response, err := index.Search(SearchRequest{Method: "POST", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if response.Total != 1 || response.Summary.PV != 1 || response.Entries[0].Path != "/b" {
		t.Fatalf("unexpected response: %+v", response)
	}

	// Appending continues from the previous offset.
	writeLog(t, logDir, `10.0.0.3 - - [10/Oct/2000:13:57:36 -0700] "GET /c HTTP/1.1" 200 50 "-" "curl/8.0"`)
	response, err = index.Search(SearchRequest{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if response.Total != 3 {
		t.Fatalf("expected 3 entries, got %d", response.Total)
	}

	path := filepath.Join(t.TempDir(), "index")
	index2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer index2.Close()
	status, err := index2.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.TotalDocuments != 0 {
		t.Fatalf("a fresh index must be empty, got %d", status.TotalDocuments)
	}
}

func TestDashboard(t *testing.T) {
	logDir := t.TempDir()
	writeLog(t, logDir,
		`10.0.0.1 - - [10/Oct/2000:13:55:36 -0700] "GET /a HTTP/1.1" 200 100 "-" "curl/8.0"`,
		`10.0.0.1 - - [10/Oct/2000:14:55:36 -0700] "GET /a HTTP/1.1" 200 50 "-" "curl/8.0"`,
		`10.0.0.2 - - [10/Oct/2000:14:56:36 -0700] "GET /b HTTP/1.1" 404 20 "-" "Mozilla/5.0 (Linux; Android 13) Chrome/120.0"`,
	)
	index := openTestIndex(t, logDir)
	response, err := index.Dashboard(DashboardRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if response.Summary.TotalPV != 3 || response.Summary.TotalUV != 2 || response.Summary.TotalTraffic != 170 {
		t.Fatalf("unexpected summary: %+v", response.Summary)
	}
	if len(response.TopURLs) == 0 || response.TopURLs[0].URL != "/a" {
		t.Fatalf("unexpected top urls: %+v", response.TopURLs)
	}
	if len(response.DailyStats) != 1 {
		t.Fatalf("unexpected daily stats: %+v", response.DailyStats)
	}
	_ = time.Now()
}
