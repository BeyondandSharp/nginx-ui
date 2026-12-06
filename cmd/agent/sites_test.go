package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type sitesListResponse struct {
	ConfDir string      `json:"conf_dir"`
	Data    []agentSite `json:"data"`
}

func listSites(t *testing.T, s *server, query string) sitesListResponse {
	t.Helper()
	recorder := doHandler(s.handleAgentSites, http.MethodGet, "/api/agent/sites"+query, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("sites status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var response sitesListResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode sites: %v", err)
	}
	return response
}

func siteByName(t *testing.T, response sitesListResponse, name string) agentSite {
	t.Helper()
	for _, site := range response.Data {
		if site.Name == name {
			return site
		}
	}
	t.Fatalf("site %q not found in %+v", name, response.Data)
	return agentSite{}
}

func TestSitesListKinds(t *testing.T) {
	s, confDir := newTestServer(t)
	available := filepath.Join(confDir, "sites-available")
	enabled := filepath.Join(confDir, "sites-enabled")
	for _, dir := range []string{available, enabled} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	writeTestFile(t, filepath.Join(available, "symlinked"), "symlinked content", 0o644)
	writeTestFile(t, filepath.Join(available, "plain"), "plain content", 0o644)
	writeTestFile(t, filepath.Join(available, "disabled"), "disabled content", 0o644)
	writeTestFile(t, filepath.Join(available, "maint"), "maintenance content", 0o644)
	writeTestFile(t, filepath.Join(available, "maintfile"), "maintenance file", 0o644)
	symlinkTestFile(t, "../sites-available/symlinked", filepath.Join(enabled, "symlinked"))
	writeTestFile(t, filepath.Join(enabled, "plain"), "enabled as regular file", 0o644)
	symlinkTestFile(t, "../sites-available/maint", filepath.Join(enabled, "maint"+maintenanceSuffix))
	writeTestFile(t, filepath.Join(enabled, "maintfile"+maintenanceSuffix), "marker", 0o644)
	if err := os.Mkdir(filepath.Join(available, "somedir"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	writeTestFile(t, outside, "outside", 0o644)
	symlinkTestFile(t, outside, filepath.Join(available, "escape"))

	response := listSites(t, s, "")
	if response.ConfDir != confDir {
		t.Fatalf("conf_dir = %q", response.ConfDir)
	}

	symlinked := siteByName(t, response, "symlinked")
	if symlinked.Status != siteStatusEnabled || symlinked.EnabledKind != siteKindSymlink ||
		symlinked.EnabledTarget != "../sites-available/symlinked" {
		t.Fatalf("symlinked = %+v", symlinked)
	}
	if symlinked.AvailablePath != filepath.Join(available, "symlinked") {
		t.Fatalf("available_path = %q", symlinked.AvailablePath)
	}
	if symlinked.ContentSHA256 != nil || symlinked.Content != nil || symlinked.ContentOmitted {
		t.Fatalf("content should be omitted without with_content: %+v", symlinked)
	}

	plain := siteByName(t, response, "plain")
	if plain.Status != siteStatusEnabled || plain.EnabledKind != siteKindFile || plain.EnabledTarget != "" {
		t.Fatalf("plain = %+v", plain)
	}

	disabled := siteByName(t, response, "disabled")
	if disabled.Status != siteStatusDisabled || disabled.EnabledKind != "" {
		t.Fatalf("disabled = %+v", disabled)
	}

	maint := siteByName(t, response, "maint")
	if maint.Status != siteStatusMaintenance || maint.EnabledKind != siteKindSymlink {
		t.Fatalf("maint = %+v", maint)
	}

	maintfile := siteByName(t, response, "maintfile")
	if maintfile.Status != siteStatusMaintenance || maintfile.EnabledKind != siteKindFile {
		t.Fatalf("maintfile = %+v", maintfile)
	}

	for _, site := range response.Data {
		if site.Name == "somedir" {
			t.Fatalf("directory listed as a site")
		}
	}
	escape := siteByName(t, response, "escape")
	if escape.Error == "" {
		t.Fatalf("escaping symlink should carry an error: %+v", escape)
	}

	// The name filter returns a single entry.
	filtered := listSites(t, s, "?name=plain")
	if len(filtered.Data) != 1 || filtered.Data[0].Name != "plain" {
		t.Fatalf("filtered = %+v", filtered.Data)
	}
}

func TestSitesListContentLimits(t *testing.T) {
	s, confDir := newTestServer(t)
	available := filepath.Join(confDir, "sites-available")
	// Sorted first, so it fits in the budget before the large files consume it.
	writeTestFile(t, filepath.Join(available, "aaa-small"), "hello", 0o644)
	writeTestFile(t, filepath.Join(available, "large"), strings.Repeat("a", maxSiteContentBytes+1), 0o644)
	// Seven 2 MiB files fit in the 16 MiB budget; the eighth is omitted.
	for index := 0; index < 8; index++ {
		name := "big" + string(rune('0'+index))
		writeTestFile(t, filepath.Join(available, name), strings.Repeat("b", maxSiteContentBytes), 0o644)
	}

	response := listSites(t, s, "?with_content=1")
	small := siteByName(t, response, "aaa-small")
	if small.Content == nil || *small.Content != "hello" {
		t.Fatalf("small content = %v", small.Content)
	}
	if small.ContentSHA256 == nil || *small.ContentSHA256 != sha256Hex([]byte("hello")) {
		t.Fatalf("small sha = %v", small.ContentSHA256)
	}
	if small.ContentOmitted {
		t.Fatalf("small should not be omitted")
	}

	large := siteByName(t, response, "large")
	if !large.ContentOmitted || large.Content != nil || large.ContentSHA256 != nil {
		t.Fatalf("large = %+v", large)
	}

	omittedByTotal := 0
	for _, site := range response.Data {
		if site.ContentOmitted {
			omittedByTotal++
		}
	}
	if omittedByTotal < 2 {
		t.Fatalf("expected total-size omission as well, got %d", omittedByTotal)
	}

	// Timestamps decode from RFC 3339.
	if small.ModifiedAt.IsZero() || time.Since(small.ModifiedAt) > time.Hour {
		t.Fatalf("modified_at = %v", small.ModifiedAt)
	}
}

func TestSitesListReadError(t *testing.T) {
	s, confDir := newTestServer(t)
	// No sites-available directory at all.
	recorder := doHandler(s.handleAgentSites, http.MethodGet, "/api/agent/sites", nil)
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("missing sites-available: status = %d", recorder.Code)
	}

	// A dangling symlink is listed with a per-entry error.
	available := filepath.Join(confDir, "sites-available")
	if err := os.MkdirAll(available, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	symlinkTestFile(t, filepath.Join(available, "missing-target"), filepath.Join(available, "dangling"))
	response := listSites(t, s, "")
	if len(response.Data) != 1 || response.Data[0].Name != "dangling" || response.Data[0].Error == "" {
		t.Fatalf("dangling symlink = %+v", response.Data)
	}
}
