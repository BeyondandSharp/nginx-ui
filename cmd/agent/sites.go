package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// maxSiteContentBytes caps one site file returned with with_content=1.
	maxSiteContentBytes = 2 << 20
	// maxSitesContentBytes caps the total content returned by one list call.
	maxSitesContentBytes = 16 << 20
	// maintenanceSuffix mirrors the marker the full binary uses when a site is
	// put into maintenance mode.
	maintenanceSuffix = "_nginx_ui_maintenance"
)

const (
	siteStatusEnabled     = "enabled"
	siteStatusDisabled    = "disabled"
	siteStatusMaintenance = "maintenance"

	siteKindSymlink = "symlink"
	siteKindFile    = "file"
)

// agentSite is one entry of GET /api/agent/sites. The shape is documented in
// design/sites-upstream.md §4.2 and consumed by internal/agentnode.
type agentSite struct {
	Name           string    `json:"name"`
	AvailablePath  string    `json:"available_path"`
	ModifiedAt     time.Time `json:"modified_at"`
	Size           int64     `json:"size"`
	Status         string    `json:"status"`
	EnabledKind    string    `json:"enabled_kind"`
	EnabledTarget  string    `json:"enabled_target,omitempty"`
	ContentSHA256  *string   `json:"content_sha256"`
	Content        *string   `json:"content,omitempty"`
	ContentOmitted bool      `json:"content_omitted"`
	Error          string    `json:"error"`
}

// handleAgentSites reports the site files on disk. The agent does not parse or
// render configuration: the controller uses these facts to list sites and to
// read current content for editing.
func (s *server) handleAgentSites(w http.ResponseWriter, r *http.Request) {
	confDir := s.nginx.confDir()
	availableDir := filepath.Join(confDir, "sites-available")

	entries, err := os.ReadDir(availableDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError,
			apiError("config", 50000, "failed to read sites-available: {0}", err.Error()))
		return
	}

	withContent := queryFlag(r, "with_content")
	nameFilter := strings.TrimSpace(queryValue(r, "name"))

	data := make([]agentSite, 0, len(entries))
	totalContent := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if nameFilter != "" && !fsHostSamePath(entry.Name(), nameFilter) {
			continue
		}

		path := filepath.Join(availableDir, entry.Name())
		site := agentSite{
			Name:          entry.Name(),
			AvailablePath: path,
			Status:        siteStatusDisabled,
		}

		// Follow the entry (it may be a symlink) for metadata, but never read
		// a link that escapes the configuration directory.
		info, statErr := os.Stat(path)
		if statErr != nil {
			site.Error = statErr.Error()
		} else if info.IsDir() {
			continue
		} else {
			site.ModifiedAt = info.ModTime()
			site.Size = info.Size()
			if !isUnderDirectory(path, confDir) {
				site.Error = "site file is outside the nginx conf dir"
			}
		}

		site.Status, site.EnabledKind, site.EnabledTarget = s.siteEnabledState(confDir, entry.Name())

		if withContent && site.Error == "" {
			if site.Size > maxSiteContentBytes {
				site.ContentOmitted = true
			} else if content, readErr := os.ReadFile(path); readErr != nil {
				site.Error = readErr.Error()
				site.ContentOmitted = true
			} else if totalContent+len(content) > maxSitesContentBytes {
				site.ContentOmitted = true
			} else {
				text := string(content)
				digest := sha256.Sum256(content)
				sum := hex.EncodeToString(digest[:])
				site.Content = &text
				site.ContentSHA256 = &sum
				totalContent += len(content)
			}
		}

		data = append(data, site)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"conf_dir": confDir,
		"data":     data,
	})
}

// siteEnabledState derives the enabled/disabled/maintenance status of a site
// from sites-enabled. It uses Lstat so a symlink is reported as a symlink even
// when the target is missing, and it does not require the target to exist.
func (s *server) siteEnabledState(confDir, name string) (status, kind, target string) {
	enabledDir := filepath.Join(confDir, "sites-enabled")
	for _, candidate := range fsHostEnabledLinkNames(name) {
		if status, kind, target, ok := lstatEnabledState(filepath.Join(enabledDir, candidate)); ok {
			return status, kind, target
		}
	}
	for _, candidate := range fsHostEnabledLinkNames(name + maintenanceSuffix) {
		if _, kind, _, ok := lstatEnabledState(filepath.Join(enabledDir, candidate)); ok {
			return siteStatusMaintenance, kind, ""
		}
	}
	return siteStatusDisabled, "", ""
}

func lstatEnabledState(path string) (status, kind, target string, ok bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", "", "", false
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		link, _ := os.Readlink(path)
		return siteStatusEnabled, siteKindSymlink, link, true
	case info.Mode().IsRegular():
		return siteStatusEnabled, siteKindFile, "", true
	default:
		// Directories and device nodes are not site entries.
		return "", "", "", false
	}
}

// queryFlag reads a boolean-ish query value. The controller sends 1/true.
func queryFlag(r *http.Request, key string) bool {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
