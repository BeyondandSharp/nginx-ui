package auditmodule

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cosysettings "github.com/uozi-tech/cosy/settings"
)

// maxAuditFileSize bounds one audit file before it rotates to .1.
const maxAuditFileSize = 8 << 20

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

// SetEnabled controls whether the audit middleware records requests.
func SetEnabled(enabled bool) {
	storeEnabled.Store(enabled)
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
	storeMu.Lock()
	defer storeMu.Unlock()
	entries := make([]Entry, 0)
	for _, path := range []string{storePath() + ".1", storePath()} {
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			var entry Entry
			if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
				continue
			}
			entries = append(entries, entry)
		}
		_ = file.Close()
	}
	matched := make([]Entry, 0, limit)
	for i := len(entries) - 1; i >= 0 && len(matched) < limit; i-- {
		if filter.matches(entries[i]) {
			matched = append(matched, entries[i])
		}
	}
	return matched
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
