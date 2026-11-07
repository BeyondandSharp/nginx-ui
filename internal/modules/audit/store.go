package auditmodule

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cosysettings "github.com/uozi-tech/cosy/settings"
)

const (
	// maxAuditFileSize bounds one audit file before it rotates to .1.
	maxAuditFileSize = 8 << 20
	// defaultAuditRetentionDays is how long entries are kept without an
	// NGINX_UI_AUDIT_RETENTION_DAYS override. Zero keeps them indefinitely.
	defaultAuditRetentionDays = 30
	// maxExportEntries bounds one export so a large trail cannot be streamed
	// without limit.
	maxExportEntries = 10000
)

// Entry is one recorded request. It never carries headers, bodies or secrets.
type Entry struct {
	Time      time.Time `json:"time"`
	RequestID string    `json:"request_id,omitempty"`
	UserID    string    `json:"user_id,omitempty"`
	IP        string    `json:"ip,omitempty"`
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Status    string    `json:"status,omitempty"`
	Latency   string    `json:"latency,omitempty"`
}

var (
	storeMu      sync.Mutex
	storeEnabled atomic.Bool
)

// SetEnabled controls whether the audit middleware records requests. Enabling
// also prunes entries outside the retention window.
func SetEnabled(enabled bool) {
	storeEnabled.Store(enabled)
	if enabled {
		storeMu.Lock()
		pruneLocked(time.Now())
		storeMu.Unlock()
	}
}

// Enabled reports whether request recording is on.
func Enabled() bool {
	return storeEnabled.Load()
}

func storePath() string {
	if custom := strings.TrimSpace(os.Getenv("NGINX_UI_AUDIT_PATH")); custom != "" {
		return custom
	}
	dir := filepath.Dir(cosysettings.ConfPath)
	if dir == "." || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "audit.jsonl")
}

// Record appends one entry. Failures never block the request path.
func Record(entry Entry) {
	if !storeEnabled.Load() {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	if info, err := os.Stat(storePath()); err == nil && info.Size() >= maxAuditFileSize {
		_ = os.Rename(storePath(), storePath()+".1")
		pruneLocked(time.Now())
	}
	file, err := os.OpenFile(storePath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_ = json.NewEncoder(file).Encode(entry)
	_ = file.Close()
}

// Filter narrows an audit search. Zero fields match everything.
type Filter struct {
	Method string
	UserID string
	Path   string
	Since  time.Time
}

// List returns the newest matching entries, up to limit. A non-positive limit
// returns an empty list.
func List(limit int, filter Filter) []Entry {
	if limit <= 0 {
		return []Entry{}
	}
	entries := matchingEntries(filter, limit)
	return entries
}

// All returns every matching entry within the retention window, newest first,
// capped at maxExportEntries.
func All(filter Filter) []Entry {
	return matchingEntries(filter, maxExportEntries)
}

func matchingEntries(filter Filter, limit int) []Entry {
	storeMu.Lock()
	defer storeMu.Unlock()
	cutoff := retentionCutoff(time.Now())
	entries := make([]Entry, 0)
	for _, path := range []string{storePath() + ".1", storePath()} {
		entries = append(entries, readEntriesLocked(path)...)
	}
	matched := make([]Entry, 0, limit)
	for i := len(entries) - 1; i >= 0 && len(matched) < limit; i-- {
		entry := entries[i]
		if !cutoff.IsZero() && entry.Time.Before(cutoff) {
			continue
		}
		if filter.matches(entry) {
			matched = append(matched, entry)
		}
	}
	return matched
}

func readEntriesLocked(path string) []Entry {
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	entries := make([]Entry, 0)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var entry Entry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

// retentionCutoff returns the oldest entry time still kept, or the zero time
// when retention is disabled.
func retentionCutoff(now time.Time) time.Time {
	days := defaultAuditRetentionDays
	if raw := strings.TrimSpace(os.Getenv("NGINX_UI_AUDIT_RETENTION_DAYS")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err == nil {
			days = parsed
		}
	}
	if days <= 0 {
		return time.Time{}
	}
	return now.Add(-time.Duration(days) * 24 * time.Hour)
}

// pruneLocked rewrites both audit files without entries outside the retention
// window. The caller holds storeMu.
func pruneLocked(now time.Time) {
	cutoff := retentionCutoff(now)
	if cutoff.IsZero() {
		return
	}
	for _, path := range []string{storePath(), storePath() + ".1"} {
		entries := readEntriesLocked(path)
		if len(entries) == 0 {
			continue
		}
		kept := make([]Entry, 0, len(entries))
		for _, entry := range entries {
			if !entry.Time.Before(cutoff) {
				kept = append(kept, entry)
			}
		}
		if len(kept) == len(entries) {
			continue
		}
		temp := path + ".tmp"
		file, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			continue
		}
		encoder := json.NewEncoder(file)
		for _, entry := range kept {
			_ = encoder.Encode(entry)
		}
		_ = file.Close()
		_ = os.Rename(temp, path)
	}
}

func (f Filter) matches(entry Entry) bool {
	if f.Method != "" && !strings.EqualFold(entry.Method, f.Method) {
		return false
	}
	if f.UserID != "" && entry.UserID != f.UserID {
		return false
	}
	if f.Path != "" && !strings.Contains(entry.Path, f.Path) {
		return false
	}
	if !f.Since.IsZero() && entry.Time.Before(f.Since) {
		return false
	}
	return true
}
