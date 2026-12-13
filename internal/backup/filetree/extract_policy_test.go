package filetree

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type archiveTestEntry struct {
	name    string
	content string
	mode    os.FileMode
}

// writeTestArchive writes a zip archive with the given entries and returns its
// path.
func writeTestArchive(t *testing.T, entries []archiveTestEntry) string {
	t.Helper()
	zipPath := filepath.Join(t.TempDir(), "archive.zip")
	file, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create archive: %v", err)
	}
	writer := zip.NewWriter(file)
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
	if err := file.Close(); err != nil {
		t.Fatalf("close archive file: %v", err)
	}
	return zipPath
}

func TestExtractZipWithReportExcludesEntries(t *testing.T) {
	zipPath := writeTestArchive(t, []archiveTestEntry{
		{name: "nginx.conf", content: "events {}"},
		{name: "conf.d/nginx-ui.conf", content: "proxy_pass nginx-ui;"},
		{name: "conf.d/site.conf", content: "server {}"},
	})
	destination := filepath.Join(t.TempDir(), "candidate")

	report, err := ExtractZipWithReport(zipPath, destination, Policy{
		Exclude: []string{"conf.d/nginx-ui.conf", "conf.d/absent.conf"},
	})
	if err != nil {
		t.Fatalf("extract with exclusions: %v", err)
	}
	if !equalStrings(report.Excluded, []string{"conf.d/nginx-ui.conf"}) {
		t.Fatalf("report.Excluded = %v, want [conf.d/nginx-ui.conf]", report.Excluded)
	}
	if _, err := os.Stat(filepath.Join(destination, "conf.d", "nginx-ui.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("excluded entry was extracted: %v", err)
	}
	if content, err := os.ReadFile(filepath.Join(destination, "conf.d", "site.conf")); err != nil || string(content) != "server {}" {
		t.Fatalf("kept entry = %q, %v", content, err)
	}
}

func TestExtractZipWithReportDropsExcludedUnsafeSymlink(t *testing.T) {
	zipPath := writeTestArchive(t, []archiveTestEntry{
		{name: "nginx.conf", content: "events {}"},
		{name: "evil", content: "/etc/passwd", mode: os.ModeSymlink | 0o777},
	})
	destination := filepath.Join(t.TempDir(), "candidate")

	report, err := ExtractZipWithReport(zipPath, destination, Policy{Exclude: []string{"evil"}})
	if err != nil {
		t.Fatalf("an excluded entry must not be validated or extracted: %v", err)
	}
	if !equalStrings(report.Excluded, []string{"evil"}) {
		t.Fatalf("report.Excluded = %v, want [evil]", report.Excluded)
	}
	if _, err := os.Lstat(filepath.Join(destination, "evil")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("excluded symlink was extracted: %v", err)
	}
}

func TestExtractZipZeroPolicyIsUnchanged(t *testing.T) {
	zipPath := writeTestArchive(t, []archiveTestEntry{
		{name: "a.conf", content: "a"},
		{name: "b.conf", content: "b"},
	})
	destination := filepath.Join(t.TempDir(), "candidate")

	report, err := ExtractZipWithReport(zipPath, destination, Policy{})
	if err != nil {
		t.Fatalf("extract with zero policy: %v", err)
	}
	if len(report.Excluded) != 0 {
		t.Fatalf("report.Excluded = %v, want none", report.Excluded)
	}
	for _, name := range []string{"a.conf", "b.conf"} {
		if _, err := os.Stat(filepath.Join(destination, name)); err != nil {
			t.Fatalf("entry %q missing: %v", name, err)
		}
	}
	// The legacy entry points keep working with a zero policy too.
	if err := ExtractZip(zipPath, filepath.Join(t.TempDir(), "plain")); err != nil {
		t.Fatalf("ExtractZip: %v", err)
	}
	if err := ExtractNginxZip(zipPath, filepath.Join(t.TempDir(), "nginx"), t.TempDir(), ""); err != nil {
		t.Fatalf("ExtractNginxZip: %v", err)
	}
}

func TestExtractZipEntryLimit(t *testing.T) {
	zipPath := writeTestArchive(t, []archiveTestEntry{
		{name: "a.conf", content: "a"},
		{name: "b.conf", content: "b"},
	})
	destination := filepath.Join(t.TempDir(), "candidate")

	_, err := ExtractZipWithReport(zipPath, destination, Policy{MaxEntries: 1})
	if !errors.Is(err, ErrArchiveTooManyEntries) {
		t.Fatalf("err = %v, want ErrArchiveTooManyEntries", err)
	}
	if _, statErr := os.Stat(destination); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("the entry limit must be checked before writing: %v", statErr)
	}

	// The limit is inclusive.
	if _, err := ExtractZipWithReport(zipPath, destination, Policy{MaxEntries: 2}); err != nil {
		t.Fatalf("extract at the entry limit: %v", err)
	}
}

func TestExtractZipUncompressedSizeLimit(t *testing.T) {
	zipPath := writeTestArchive(t, []archiveTestEntry{
		{name: "a.conf", content: "12345"},
	})
	destination := filepath.Join(t.TempDir(), "candidate")

	_, err := ExtractZipWithReport(zipPath, destination, Policy{MaxTotalUncompressedBytes: 4})
	if !errors.Is(err, ErrArchiveTooLarge) {
		t.Fatalf("err = %v, want ErrArchiveTooLarge", err)
	}
	if _, statErr := os.Stat(destination); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("the size limit must be checked before writing: %v", statErr)
	}

	if _, err := ExtractZipWithReport(zipPath, destination, Policy{MaxTotalUncompressedBytes: 5}); err != nil {
		t.Fatalf("extract at the size limit: %v", err)
	}
}

func TestExtractZipInvalidArchiveError(t *testing.T) {
	zipPath := writeTestArchive(t, []archiveTestEntry{{name: "../escape.conf", content: "x"}})
	_, err := ExtractZipWithReport(zipPath, filepath.Join(t.TempDir(), "candidate"), Policy{})
	if err == nil {
		t.Fatal("unsafe archive path accepted")
	}
	var invalid *InvalidArchiveError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v, want an InvalidArchiveError", err)
	}
	if errors.Is(err, ErrArchiveTooLarge) || errors.Is(err, ErrArchiveTooManyEntries) {
		t.Fatalf("err = %v, want no limit sentinel", err)
	}

	missing := filepath.Join(t.TempDir(), "missing.zip")
	_, err = ExtractZipWithReport(missing, filepath.Join(t.TempDir(), "candidate"), Policy{})
	if !errors.As(err, &invalid) {
		t.Fatalf("missing archive: err = %v, want an InvalidArchiveError", err)
	}
}

func TestExtractZipRejectsInvalidExcludePath(t *testing.T) {
	zipPath := writeTestArchive(t, []archiveTestEntry{{name: "a.conf", content: "a"}})
	for _, exclude := range []string{"", "../a.conf", "/a.conf", `a\b.conf`, "a/../b.conf"} {
		_, err := ExtractZipWithReport(zipPath, filepath.Join(t.TempDir(), "candidate"), Policy{Exclude: []string{exclude}})
		if err == nil {
			t.Fatalf("exclude %q accepted", exclude)
		}
		var invalid *InvalidArchiveError
		if errors.As(err, &invalid) {
			t.Fatalf("exclude %q must be reported as a caller error, got %v", exclude, err)
		}
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
