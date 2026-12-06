package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpgradeAuditJSONL(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, auditFileName)
	logger := newAuditLogger(path)

	fixedTime := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	probe, err := json.Marshal(auditEvent{Time: fixedTime, Event: auditUpgradeRequested, UpgradeID: testUpgradeIDOne, Reason: "entry-00"})
	if err != nil {
		t.Fatalf("marshal probe: %v", err)
	}
	lineBytes := int64(len(probe)) + 1
	// Holding exactly five lines per file makes the sixth append rotate.
	logger.writer.maxBytes = lineBytes * 5

	const entries = 10
	for index := 0; index < entries; index++ {
		event := auditEvent{
			Time:      fixedTime,
			Event:     auditUpgradeRequested,
			UpgradeID: testUpgradeIDOne,
			Reason:    fmt.Sprintf("entry-%02d", index),
		}
		if err := logger.write(event); err != nil {
			t.Fatalf("write audit entry %d: %v", index, err)
		}
	}

	for _, current := range []string{path, path + ".1"} {
		info, err := os.Stat(current)
		if err != nil {
			t.Fatalf("stat %s: %v", current, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v, want 0600", current, info.Mode().Perm())
		}
	}

	rotated := readAuditFile(t, path+".1")
	current := readAuditFile(t, path)
	if len(rotated) != 5 || len(current) != 5 {
		t.Fatalf("rotated=%d current=%d, want 5/5", len(rotated), len(current))
	}
	combined := append(rotated, current...)
	for index, event := range combined {
		want := fmt.Sprintf("entry-%02d", index)
		if event.Reason != want {
			t.Fatalf("entry %d reason = %q, want %q", index, event.Reason, want)
		}
		if event.UpgradeID != testUpgradeIDOne || event.Event != auditUpgradeRequested {
			t.Fatalf("entry %d = %+v", index, event)
		}
	}
}

func readAuditFile(t *testing.T, path string) []auditEvent {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var events []auditEvent
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event auditEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		events = append(events, event)
	}
	return events
}

func TestUpgradeHistoryRotates(t *testing.T) {
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, upgradeHistoryFileName)
	writer := newJSONLWriter(path)
	writer.maxBytes = 256

	state := &upgradeState{UpgradeID: testUpgradeIDOne, Phase: upgradePhaseStaged}
	for index := 0; index < 20; index++ {
		entry := map[string]any{"index": index, "state": state}
		if err := writer.append(entry); err != nil {
			t.Fatalf("append history %d: %v", index, err)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("history file: %v", err)
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("history was not rotated: %v", err)
	}
	raw, err := os.ReadFile(path + ".1")
	if err != nil {
		t.Fatalf("read rotated history: %v", err)
	}
	if !strings.Contains(string(raw), `"index"`) {
		t.Fatalf("rotated history content = %q", raw)
	}
}

func TestServiceRestartCommandValidation(t *testing.T) {
	valid := []string{
		"/etc/init.d/nginx-ui restart",
		"/etc/init.d/nginx-ui-agent restart",
		"/bin/sh /usr/local/bin/restart-agent.sh",
		"/usr/bin/systemctl restart nginx-ui",
		"/usr/bin/systemctl restart nginx-ui-agent",
		"/usr/sbin/service nginx-ui restart",
		"/usr/sbin/service nginx-ui-agent restart",
	}
	for _, command := range valid {
		if err := validateServiceRestartCmd(command); err != nil {
			t.Fatalf("validateServiceRestartCmd(%q) = %v, want nil", command, err)
		}
	}

	invalid := []string{
		"",
		"/etc/init.d/nginx restart",
		"/etc/init.d/nginx stop",
		"/usr/bin/systemctl restart nginx",
		"/usr/sbin/service nginx stop",
		"/usr/sbin/nginx -s reload",
		"/usr/sbin/nginx -s stop",
		"/bin/sh -c 'service nginx restart'",
		"/bin/sh -c 'restart nginx'",
		"/bin/sh -c '/etc/init.d/nginx reload'",
		"/bin/sh -c 'systemctl restart nginx; systemctl restart nginx-ui'",
	}
	for _, command := range invalid {
		if err := validateServiceRestartCmd(command); err == nil {
			t.Fatalf("validateServiceRestartCmd(%q) = nil, want an error", command)
		}
	}
}

// TestServiceRestartNginxWordGuard covers the lead's word-boundary ruling on
// the pure guard: "nginx-ui"/"nginx-ui-agent" are different services while a
// complete "nginx" word (or end of command) always means nginx itself.
func TestServiceRestartNginxWordGuard(t *testing.T) {
	accepted := []string{
		"/etc/init.d/nginx-ui restart",
		"systemctl restart nginx-ui",
		"service nginx-ui restart",
		"systemctl restart nginx-ui-agent",
		"service nginx-ui-agent restart",
	}
	for _, command := range accepted {
		if restartCommandTouchesNginx(strings.ToLower(command)) {
			t.Fatalf("guard rejected %q, want it accepted (nginx-ui is not nginx)", command)
		}
	}

	rejected := []string{
		"/etc/init.d/nginx restart",
		"systemctl restart nginx",
		"service nginx stop",
		"nginx -s reload",
		"nginx -s stop",
		"sh -c 'systemctl restart nginx; systemctl restart nginx-ui'",
		"sh -c 'restart nginx'",
		"sh -c 'service nginx restart'",
		"/usr/sbin/nginx -s reload",
	}
	for _, command := range rejected {
		if !restartCommandTouchesNginx(strings.ToLower(command)) {
			t.Fatalf("guard accepted %q, want it rejected", command)
		}
	}
}

// TestServiceRestartRequiresAbsolutePath documents the independent CONTRACT §8
// rule: systemctl/service must still be given by absolute path. The word guard
// accepts their nginx-ui service name; the path guard is what rejects the bare
// forms.
func TestServiceRestartRequiresAbsolutePath(t *testing.T) {
	for _, command := range []string{
		"systemctl restart nginx-ui",
		"service nginx-ui restart",
	} {
		err := validateServiceRestartCmd(command)
		if err == nil {
			t.Fatalf("validateServiceRestartCmd(%q) = nil, want the absolute-path error", command)
		}
		if !strings.Contains(err.Error(), "absolute path") {
			t.Fatalf("validateServiceRestartCmd(%q) error = %v, want the absolute-path error", command, err)
		}
	}
}
