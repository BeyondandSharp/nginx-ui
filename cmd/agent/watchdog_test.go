package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type watchdogTestClock struct {
	current time.Time
}

func (c *watchdogTestClock) now() time.Time {
	return c.current
}

func (c *watchdogTestClock) sleep(duration time.Duration) {
	c.current = c.current.Add(duration)
}

func newWatchdogHealthServer(t *testing.T, version string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, healthResponse{Status: "ok", Version: version, InstanceID: "test-instance"})
	}))
	t.Cleanup(server.Close)
	return server
}

func newWatchdogTestOptions(t *testing.T, dataDir, baseURL string, clock *watchdogTestClock) watchdogOptions {
	t.Helper()
	return watchdogOptions{
		StatePath: filepath.Join(dataDir, upgradeStateFileName),
		BaseURL:   baseURL,
		Now:       clock.now,
		Sleep:     clock.sleep,
		Audit:     newAuditLogger(filepath.Join(dataDir, auditFileName)),
		History:   newJSONLWriter(filepath.Join(dataDir, upgradeHistoryFileName)),
	}
}

func TestUpgradeWatchdogSuccess(t *testing.T) {
	dataDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "nginx-ui-agent")
	previous := target + upgradePreviousSuffix
	writeTestFile(t, target, "new-agent-binary", 0o755)
	writeTestFile(t, previous, "old-agent-binary", 0o755)

	clock := &watchdogTestClock{current: time.Now()}
	statePath := filepath.Join(dataDir, upgradeStateFileName)
	state := &upgradeState{
		UpgradeID:    testUpgradeIDOne,
		Phase:        upgradePhaseReplaced,
		FromVersion:  "v3.0.5+agent.old",
		ToVersion:    testUpgradeVersionOne,
		SHA256:       "abcd",
		TargetPath:   target,
		PreviousPath: previous,
		RestartCmd:   "/bin/true",
		Deadline:     clock.now().Add(10 * time.Second),
	}
	if err := writeUpgradeStateFile(statePath, state); err != nil {
		t.Fatalf("write state: %v", err)
	}

	restarted := false
	options := newWatchdogTestOptions(t, dataDir, newWatchdogHealthServer(t, testUpgradeVersionOne).URL, clock)
	options.Restart = func(*upgradeState) { restarted = true }

	if code := runWatchdog(options); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if restarted {
		t.Fatalf("restart ran for a successful boot")
	}
	updated, err := readUpgradeStateFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if updated == nil || updated.Phase != upgradePhaseBootOK {
		t.Fatalf("state = %+v, want boot_ok", updated)
	}
	if content, _ := os.ReadFile(target); string(content) != "new-agent-binary" {
		t.Fatalf("target was modified: %q", content)
	}
	events := readAuditEvents(t, filepath.Join(dataDir, auditFileName))
	if names := auditEventNames(events); len(names) != 1 || names[0] != auditWatchdogBootOK {
		t.Fatalf("audit events = %v", names)
	}
}

func TestUpgradeWatchdogRollback(t *testing.T) {
	dataDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "nginx-ui-agent")
	previous := target + upgradePreviousSuffix
	writeTestFile(t, target, "broken-agent-binary", 0o755)
	writeTestFile(t, previous, "old-agent-binary", 0o755)

	clock := &watchdogTestClock{current: time.Now()}
	statePath := filepath.Join(dataDir, upgradeStateFileName)
	state := &upgradeState{
		UpgradeID:    testUpgradeIDOne,
		Phase:        upgradePhaseReplaced,
		FromVersion:  "v3.0.5+agent.old",
		ToVersion:    testUpgradeVersionOne,
		TargetPath:   target,
		PreviousPath: previous,
		RestartCmd:   "/etc/init.d/nginx-ui restart",
		Deadline:     clock.now().Add(time.Second),
	}
	if err := writeUpgradeStateFile(statePath, state); err != nil {
		t.Fatalf("write state: %v", err)
	}

	// The rollback must invoke exactly the recorded service restart command.
	restartMarker := filepath.Join(t.TempDir(), "restart-invoked")
	restartScript := filepath.Join(t.TempDir(), "service-restart.sh")
	writeTestFile(t, restartScript, "#!/bin/sh\necho restart >> \""+restartMarker+"\"\n", 0o755)
	if err := writeUpgradeStateFile(statePath, &upgradeState{
		UpgradeID:    state.UpgradeID,
		Phase:        state.Phase,
		FromVersion:  state.FromVersion,
		ToVersion:    state.ToVersion,
		TargetPath:   state.TargetPath,
		PreviousPath: state.PreviousPath,
		RestartCmd:   restartScript,
		Deadline:     state.Deadline,
	}); err != nil {
		t.Fatalf("rewrite state: %v", err)
	}
	options := newWatchdogTestOptions(t, dataDir, newWatchdogHealthServer(t, "v3.0.5+agent.old").URL, clock)

	if code := runWatchdog(options); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	waitForFileContent(t, restartMarker, "restart")
	content, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(content) != "old-agent-binary" {
		t.Fatalf("target was not rolled back: %q", content)
	}
	if _, err := os.Stat(previous); !os.IsNotExist(err) {
		t.Fatalf("previous binary still present after rollback: %v", err)
	}
	updated, err := readUpgradeStateFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if updated == nil || updated.Phase != upgradePhaseRolledBack || updated.Reason == "" {
		t.Fatalf("state = %+v, want rolled_back with reason", updated)
	}
	events := readAuditEvents(t, filepath.Join(dataDir, auditFileName))
	if names := auditEventNames(events); len(names) != 1 || names[0] != auditWatchdogRolledBack {
		t.Fatalf("audit events = %v", names)
	}
	if events[0].Reason == "" || events[0].UpgradeID != testUpgradeIDOne ||
		events[0].FromVersion != "v3.0.5+agent.old" {
		t.Fatalf("audit event = %+v", events[0])
	}
}

func TestUpgradeWatchdogWaitsForReplacement(t *testing.T) {
	dataDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "nginx-ui-agent")
	previous := target + upgradePreviousSuffix
	writeTestFile(t, target, "new-agent-binary", 0o755)
	writeTestFile(t, previous, "old-agent-binary", 0o755)

	clock := &watchdogTestClock{current: time.Now()}
	statePath := filepath.Join(dataDir, upgradeStateFileName)
	staged := &upgradeState{
		UpgradeID:    testUpgradeIDOne,
		Phase:        upgradePhaseStaged,
		FromVersion:  "v3.0.5+agent.old",
		ToVersion:    testUpgradeVersionOne,
		TargetPath:   target,
		PreviousPath: previous,
		RestartCmd:   "/bin/true",
		Deadline:     clock.now().Add(10 * time.Second),
	}
	if err := writeUpgradeStateFile(statePath, staged); err != nil {
		t.Fatalf("write state: %v", err)
	}

	options := newWatchdogTestOptions(t, dataDir, newWatchdogHealthServer(t, testUpgradeVersionOne).URL, clock)
	sleepCalls := 0
	options.Sleep = func(duration time.Duration) {
		clock.current = clock.current.Add(duration)
		sleepCalls++
		if sleepCalls == 1 {
			// The pushing handler completes the rename and moves the state to
			// replaced while the watchdog is in its staged grace period.
			replaced := *staged
			replaced.Phase = upgradePhaseReplaced
			replaced.Deadline = clock.now().Add(10 * time.Second)
			_ = writeUpgradeStateFile(statePath, &replaced)
		}
	}

	if code := runWatchdog(options); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	updated, err := readUpgradeStateFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if updated == nil || updated.Phase != upgradePhaseBootOK {
		t.Fatalf("state = %+v, want boot_ok", updated)
	}
}

func TestUpgradeWatchdogTerminalStates(t *testing.T) {
	for _, phase := range []string{upgradePhaseRolledBack, upgradePhaseConfirmed, upgradePhaseBootOK} {
		t.Run(phase, func(t *testing.T) {
			dataDir := t.TempDir()
			clock := &watchdogTestClock{current: time.Now()}
			statePath := filepath.Join(dataDir, upgradeStateFileName)
			if err := writeUpgradeStateFile(statePath, &upgradeState{
				UpgradeID: testUpgradeIDOne,
				Phase:     phase,
				Deadline:  clock.now().Add(-time.Minute),
			}); err != nil {
				t.Fatalf("write state: %v", err)
			}
			options := newWatchdogTestOptions(t, dataDir, "http://127.0.0.1:1", clock)
			options.Restart = func(*upgradeState) { t.Fatalf("restart ran for a terminal state") }
			if code := runWatchdog(options); code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
		})
	}

	// A missing state file means there is nothing to watch.
	dataDir := t.TempDir()
	clock := &watchdogTestClock{current: time.Now()}
	options := newWatchdogTestOptions(t, dataDir, "http://127.0.0.1:1", clock)
	if code := runWatchdog(options); code != 0 {
		t.Fatalf("missing state exit code = %d, want 0", code)
	}
}

func TestUpgradeWatchdogMissingPrevious(t *testing.T) {
	dataDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "nginx-ui-agent")
	writeTestFile(t, target, "broken-agent-binary", 0o755)

	clock := &watchdogTestClock{current: time.Now()}
	statePath := filepath.Join(dataDir, upgradeStateFileName)
	if err := writeUpgradeStateFile(statePath, &upgradeState{
		UpgradeID:    testUpgradeIDOne,
		Phase:        upgradePhaseReplaced,
		FromVersion:  "v1",
		ToVersion:    "v2",
		TargetPath:   target,
		PreviousPath: target + upgradePreviousSuffix,
		Deadline:     clock.now().Add(time.Second),
	}); err != nil {
		t.Fatalf("write state: %v", err)
	}

	options := newWatchdogTestOptions(t, dataDir, newWatchdogHealthServer(t, "v1").URL, clock)
	options.Restart = func(*upgradeState) { t.Fatalf("restart ran without a previous binary") }
	if code := runWatchdog(options); code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	events := readAuditEvents(t, filepath.Join(dataDir, auditFileName))
	if len(events) != 1 || events[0].Event != auditWatchdogRolledBack || events[0].Reason == "" {
		t.Fatalf("audit events = %+v", events)
	}
}

func TestUpgradeWatchdogIgnoresStaleState(t *testing.T) {
	dataDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "nginx-ui-agent")
	previous := target + upgradePreviousSuffix
	writeTestFile(t, target, "new-agent-binary", 0o755)
	writeTestFile(t, previous, "old-agent-binary", 0o755)

	clock := &watchdogTestClock{current: time.Now()}
	statePath := filepath.Join(dataDir, upgradeStateFileName)
	watched := &upgradeState{
		UpgradeID:    testUpgradeIDOne,
		Phase:        upgradePhaseReplaced,
		FromVersion:  "v3.0.5+agent.old",
		ToVersion:    testUpgradeVersionOne,
		TargetPath:   target,
		PreviousPath: previous,
		Deadline:     clock.now().Add(time.Second),
	}
	if err := writeUpgradeStateFile(statePath, watched); err != nil {
		t.Fatalf("write state: %v", err)
	}

	// A newer upgrade takes the state over while this watchdog waits. It must
	// not roll back using its stale copy.
	newer := &upgradeState{
		UpgradeID:    testUpgradeIDTwo,
		Phase:        upgradePhaseReplaced,
		FromVersion:  "v6.0.0+agent.other",
		ToVersion:    "v6.0.1+agent.other",
		TargetPath:   target,
		PreviousPath: previous,
		Deadline:     clock.now().Add(10 * time.Second),
	}
	options := newWatchdogTestOptions(t, dataDir, newWatchdogHealthServer(t, "v3.0.5+agent.old").URL, clock)
	sleepCalls := 0
	options.Sleep = func(duration time.Duration) {
		clock.current = clock.current.Add(duration)
		sleepCalls++
		if sleepCalls == 1 {
			_ = writeUpgradeStateFile(statePath, newer)
		}
	}
	options.Restart = func(*upgradeState) { t.Fatalf("stale watchdog restarted the service") }

	if code := runWatchdog(options); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if content, _ := os.ReadFile(target); string(content) != "new-agent-binary" {
		t.Fatalf("stale watchdog modified the target: %q", content)
	}
	if _, err := os.Stat(previous); err != nil {
		t.Fatalf("stale watchdog consumed the previous binary: %v", err)
	}
	stored, err := readUpgradeStateFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if stored == nil || stored.UpgradeID != testUpgradeIDTwo || stored.Phase != upgradePhaseReplaced {
		t.Fatalf("state = %+v, want the newer upgrade untouched", stored)
	}
}

func TestWatchdogBaseURL(t *testing.T) {
	confPath := filepath.Join(t.TempDir(), "app.ini")
	writeTestFile(t, confPath, "[server]\nHost = 0.0.0.0\nPort = 19097\n", 0o600)
	baseURL, err := watchdogBaseURL(confPath, filepath.Dir(confPath))
	if err != nil {
		t.Fatalf("watchdogBaseURL: %v", err)
	}
	if baseURL != "http://127.0.0.1:19097" {
		t.Fatalf("baseURL = %q", baseURL)
	}

	writeTestFile(t, confPath, "[server]\nHost = 10.0.0.5\nPort = 9000\n", 0o600)
	baseURL, err = watchdogBaseURL(confPath, filepath.Dir(confPath))
	if err != nil {
		t.Fatalf("watchdogBaseURL: %v", err)
	}
	if baseURL != "http://10.0.0.5:9000" {
		t.Fatalf("baseURL = %q", baseURL)
	}
}

// Ensure the watchdog's JSON view of /healthz matches the handler.
func TestHealthzShapeMatchesWatchdogDecoder(t *testing.T) {
	server, _ := newTestServer(t)
	recorder := doHandler(server.handleHealthz, http.MethodGet, "/healthz", nil)
	var health healthResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode healthz: %v", err)
	}
	if health.Version != agentVersion() || health.InstanceID == "" {
		t.Fatalf("healthz = %+v", health)
	}
}
