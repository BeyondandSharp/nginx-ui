// Package moduleaudit persists module actions that carry credentials or
// account material. Entries deliberately omit request parameters.
package moduleaudit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	cosysettings "github.com/uozi-tech/cosy/settings"
)

type Entry struct {
	Time   time.Time `json:"time"`
	Module string    `json:"module"`
	Action string    `json:"action"`
}

var mu sync.Mutex

func path() string {
	dir := filepath.Dir(cosysettings.ConfPath)
	if dir == "." || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "module-audit.jsonl")
}

// Record appends one audit entry. Failures do not block module execution.
func Record(module, action string) {
	mu.Lock()
	defer mu.Unlock()
	f, err := os.OpenFile(path(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_ = json.NewEncoder(f).Encode(Entry{Time: time.Now().UTC(), Module: module, Action: action})
}

// List returns the newest entries first.
func List(limit int) []Entry {
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	mu.Lock()
	defer mu.Unlock()
	f, err := os.Open(path())
	if err != nil {
		return []Entry{}
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	entries := make([]Entry, 0)
	for scanner.Scan() {
		var entry Entry
		if json.Unmarshal(scanner.Bytes(), &entry) == nil {
			entries = append(entries, entry)
		}
	}
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return entries
}
