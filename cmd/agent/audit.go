package main

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"
)

const (
	// auditFileName is the agent-side audit log. It lives in the agent data
	// directory, which is /etc/nginx-ui in production.
	auditFileName = "agent-audit.log"

	// defaultAuditMaxBytes is the rotation threshold for both the audit log and
	// the upgrade history (design/certs-logs-upgrade.md §4.5.3, §4.11).
	defaultAuditMaxBytes int64 = 256 * 1024
)

// Audit event names (design/certs-logs-upgrade.md §4.11 and §4.5.4).
const (
	auditUpgradeRequested  = "upgrade_requested"
	auditUpgradeStaged     = "upgrade_staged"
	auditUpgradeRejected   = "upgrade_rejected"
	auditUpgradeRestarted  = "upgrade_restarted"
	auditUpgradeBootOK     = "upgrade_boot_ok"
	auditUpgradeConfirmed  = "upgrade_confirmed"
	auditUpgradeRolledBack = "upgrade_rolled_back"

	auditWatchdogBootOK     = "watchdog_boot_ok"
	auditWatchdogRolledBack = "watchdog_rolled_back"
)

// auditEvent is one JSONL line in the agent audit log. It records versions,
// digests, identifiers and outcomes, but never binary content or credentials.
type auditEvent struct {
	Time         time.Time `json:"time"`
	Event        string    `json:"event"`
	UpgradeID    string    `json:"upgrade_id,omitempty"`
	FromVersion  string    `json:"from_version,omitempty"`
	ToVersion    string    `json:"to_version,omitempty"`
	SHA256       string    `json:"sha256,omitempty"`
	CredentialID string    `json:"credential_id,omitempty"`
	RemoteAddr   string    `json:"remote_addr,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Result       string    `json:"result,omitempty"`
}

// jsonlWriter appends one JSON object per line to a file, rotating it to
// "<path>.1" once it would grow past maxBytes. The writer is safe for
// concurrent use; a rotation failure is reported instead of silently dropping
// the line.
type jsonlWriter struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
}

func newJSONLWriter(path string) *jsonlWriter {
	return &jsonlWriter{path: path, maxBytes: defaultAuditMaxBytes}
}

func (w *jsonlWriter) append(value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return appendJSONLine(w.path, w.maxBytes, raw)
}

// appendJSONLine writes one compact JSON line with 0600 permissions. Rotation
// happens before the append when the line would push the file over its limit,
// so no entry is ever cut in half.
func appendJSONLine(path string, maxBytes int64, line []byte) error {
	if maxBytes > 0 {
		if info, err := os.Stat(path); err == nil && info.Size() > 0 &&
			info.Size()+int64(len(line))+1 > maxBytes {
			rotated := path + ".1"
			_ = os.Remove(rotated)
			if err := os.Rename(path, rotated); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_ = file.Chmod(0o600)
	if _, err := file.Write(append(line, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// auditLogger writes the agent audit log.
type auditLogger struct {
	writer *jsonlWriter
}

func newAuditLogger(path string) *auditLogger {
	return &auditLogger{writer: newJSONLWriter(path)}
}

func (a *auditLogger) write(event auditEvent) error {
	if event.Time.IsZero() {
		event.Time = time.Now()
	}
	return a.writer.append(event)
}
