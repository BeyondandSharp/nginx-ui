package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testUpgradeIDOne   = "0f2a6c1e-7d4b-4a1f-9d2e-3b5c7a9e1f20"
	testUpgradeIDTwo   = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	testUpgradeIDThree = "9f8e7d6c-5b4a-4938-8271-605f4e3d2c1b"

	testUpgradeVersionOne = "v3.0.6+agent.202612051200"
	testUpgradeVersionTwo = "v3.0.7+agent.202612061200"

	testOldAgentBinary = "old-agent-binary"
)

// upgradeTestContext builds a request context with a verified principal, which
// is what requireNode attaches after a successful signature check.
func upgradeTestContext(authMethod string) context.Context {
	return context.WithValue(context.Background(), principalKey{}, &principal{
		CredentialID:         "credential-test",
		ControllerInstanceID: "controller-instance-test",
		AuthMethod:           authMethod,
	})
}

func doUpgradeRequest(handler http.HandlerFunc, authMethod, method, target string, body []byte) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, bytes.NewReader(body))
	request = request.WithContext(upgradeTestContext(authMethod))
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	return recorder
}

func upgradePushTarget(version, digest, upgradeID string) string {
	query := url.Values{}
	query.Set("version", version)
	query.Set("sha256", digest)
	query.Set("upgrade_id", upgradeID)
	return "/api/agent/upgrade?" + query.Encode()
}

func decodeUpgradeError(t *testing.T, recorder *httptest.ResponseRecorder) *cosyError {
	t.Helper()
	var body cosyError
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode upgrade error %q: %v", recorder.Body.String(), err)
	}
	return &body
}

// upgradeHarness wires a server with injectable upgrade seams: a temporary
// target binary that stands in for os.Executable(), a no-op verifier, a recorded
// watchdog spawn and a recorded restart.
type upgradeHarness struct {
	server  *server
	manager *upgradeManager
	confDir string
	dataDir string

	target    string
	targetDir string

	spawnMu     sync.Mutex
	spawnCount  int
	spawnTarget string
	spawnState  string

	restartMu     sync.Mutex
	restartStates []*upgradeState
	restartCh     chan *upgradeState
}

func newUpgradeHarness(t *testing.T) *upgradeHarness {
	t.Helper()
	s, confDir := newTestServer(t)
	s.cfg.ServiceRestartCmd = defaultServiceRestartCmd
	s.cfg.AgentUpgradeDeadlineSeconds = defaultUpgradeDeadlineSeconds

	harness := &upgradeHarness{
		server:    s,
		confDir:   confDir,
		dataDir:   s.cfg.DataDir,
		targetDir: t.TempDir(),
		restartCh: make(chan *upgradeState, 16),
	}
	harness.target = filepath.Join(harness.targetDir, "nginx-ui-agent")
	writeTestFile(t, harness.target, testOldAgentBinary, 0o755)

	manager := s.upgradeManager()
	manager.exePathFn = func() string { return harness.target }
	manager.verifyFn = func(path, version string) *upgradeHTTPError { return nil }
	manager.spawnWatchdogFn = func(targetPath, statePath string) error {
		harness.spawnMu.Lock()
		defer harness.spawnMu.Unlock()
		harness.spawnCount++
		harness.spawnTarget = targetPath
		harness.spawnState = statePath
		return nil
	}
	manager.restartFn = func(state *upgradeState) {
		harness.restartMu.Lock()
		harness.restartStates = append(harness.restartStates, state)
		harness.restartMu.Unlock()
		select {
		case harness.restartCh <- state:
		default:
		}
	}
	harness.manager = manager
	return harness
}

func (h *upgradeHarness) push(t *testing.T, version string, body []byte, upgradeID string) *httptest.ResponseRecorder {
	t.Helper()
	return doUpgradeRequest(h.server.handleUpgradePush, authMethodPaired, http.MethodPut,
		upgradePushTarget(version, sha256Hex(body), upgradeID), body)
}

func (h *upgradeHarness) waitRestart(t *testing.T) *upgradeState {
	t.Helper()
	select {
	case state := <-h.restartCh:
		return state
	case <-time.After(3 * time.Second):
		t.Fatalf("restart was not triggered")
		return nil
	}
}

func (h *upgradeHarness) restartCount() int {
	h.restartMu.Lock()
	defer h.restartMu.Unlock()
	return len(h.restartStates)
}

func validUpgradeBody(t *testing.T, size int) []byte {
	t.Helper()
	body := make([]byte, size)
	for index := range body {
		body[index] = byte(index % 251)
	}
	return body
}

func readAuditEvents(t *testing.T, path string) []auditEvent {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit log %s: %v", path, err)
	}
	var events []auditEvent
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event auditEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("decode audit line %q: %v", line, err)
		}
		events = append(events, event)
	}
	return events
}

func auditEventNames(events []auditEvent) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Event)
	}
	return names
}

// ---------------------------------------------------------------------------
// /healthz and /api/upgrade/current
// ---------------------------------------------------------------------------

func TestHealthzReportsVersionAndInstance(t *testing.T) {
	first, _ := newTestServer(t)
	second, _ := newTestServer(t)

	decode := func(recorder *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var payload map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode healthz: %v", err)
		}
		return payload
	}

	firstRecorder := doHandler(first.handleHealthz, http.MethodGet, "/healthz", nil)
	if firstRecorder.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", firstRecorder.Code)
	}
	firstPayload := decode(firstRecorder)
	if firstPayload["status"] != "ok" {
		t.Fatalf("status = %v", firstPayload["status"])
	}
	if firstPayload["version"] != agentVersion() {
		t.Fatalf("version = %v, want %q", firstPayload["version"], agentVersion())
	}
	firstID, _ := firstPayload["instance_id"].(string)
	if firstID == "" {
		t.Fatalf("instance_id is missing")
	}

	secondPayload := decode(doHandler(second.handleHealthz, http.MethodGet, "/healthz", nil))
	secondID, _ := secondPayload["instance_id"].(string)
	if secondID == "" {
		t.Fatalf("second instance_id is missing")
	}
	if firstID == secondID {
		t.Fatalf("instance_id is not regenerated per process: %q", firstID)
	}

	// The same process keeps its instance identifier across calls.
	if again, _ := decode(doHandler(first.handleHealthz, http.MethodGet, "/healthz", nil))["instance_id"].(string); again != firstID {
		t.Fatalf("instance_id changed within a process: %q -> %q", firstID, again)
	}
}

// ---------------------------------------------------------------------------
// Platform primitives
// ---------------------------------------------------------------------------

func TestProcessAlive(t *testing.T) {
	if !processAlive(os.Getpid()) {
		t.Fatalf("processAlive(self) = false")
	}
	if processAlive(0) || processAlive(-1) || processAlive(1<<30) {
		t.Fatalf("processAlive reported an invalid pid as alive")
	}
}

func TestFindProcessIDs(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses the Linux /proc/<pid>/comm interface")
	}
	raw, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		t.Fatalf("read own comm: %v", err)
	}
	name := strings.TrimSpace(string(raw))
	found := false
	for _, pid := range findProcessIDs(name) {
		if pid == os.Getpid() {
			found = true
		}
	}
	if !found {
		t.Fatalf("findProcessIDs(%q) did not include this process", name)
	}
	if pids := findProcessIDs("nginx-ui-agent-no-such-comm"); len(pids) != 0 {
		t.Fatalf("findProcessIDs matched unrelated processes: %v", pids)
	}
}

func TestIsExecutableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix execute bits; Windows uses executable extensions")
	}
	dir := t.TempDir()
	executable := filepath.Join(dir, "run.sh")
	writeTestFile(t, executable, "#!/bin/sh\n", 0o755)
	if !isExecutableFile(executable) {
		t.Fatalf("isExecutableFile(%s) = false", executable)
	}
	regular := filepath.Join(dir, "data.txt")
	writeTestFile(t, regular, "data\n", 0o644)
	if isExecutableFile(regular) {
		t.Fatalf("isExecutableFile(%s) = true for a non-executable file", regular)
	}
	if isExecutableFile(dir) {
		t.Fatalf("isExecutableFile(%s) = true for a directory", dir)
	}
	if isExecutableFile(filepath.Join(dir, "missing")) {
		t.Fatalf("isExecutableFile = true for a missing file")
	}
}

func TestStagedVersionEnvDropsOverride(t *testing.T) {
	t.Setenv("NGINX_UI_AGENT_VERSION", "v9.9.9-test")
	for _, entry := range stagedVersionEnv() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, "NGINX_UI_AGENT_VERSION") {
			t.Fatalf("staged version probe environment leaks NGINX_UI_AGENT_VERSION: %q", entry)
		}
	}
}

func TestBackupAndReplaceExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows replacement moves the running target aside")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "nginx-ui-agent")
	staged := filepath.Join(dir, "staged")
	backup := filepath.Join(dir, "backup")
	writeTestFile(t, target, "old-agent-binary", 0o755)
	writeTestFile(t, staged, "new-agent-binary", 0o755)
	if err := backupRunningBinary(target, backup); err != nil {
		t.Fatalf("backupRunningBinary: %v", err)
	}
	if err := replaceRunningExecutable(target, staged, backup); err != nil {
		t.Fatalf("replaceRunningExecutable: %v", err)
	}
	if got := readTestFile(t, target); got != "new-agent-binary" {
		t.Fatalf("target = %q, want the staged binary", got)
	}
	if got := readTestFile(t, backup); got != "old-agent-binary" {
		t.Fatalf("backup = %q, want the old binary", got)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatalf("staged file still exists: %v", err)
	}
}

func TestUpgradeCurrentReportsBuildInfo(t *testing.T) {
	server, _ := newTestServer(t)
	recorder := doHandler(server.handleUpgradeCurrent, http.MethodGet, "/api/upgrade/current", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var payload struct {
		Version    string `json:"version"`
		BuildID    int    `json:"build_id"`
		TotalBuild int    `json:"total_build"`
		ShortHash  string `json:"short_hash"`
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode current: %v", err)
	}
	if payload.Version != agentVersion() {
		t.Fatalf("version = %q", payload.Version)
	}
	if payload.InstanceID == "" || payload.InstanceID != server.instanceIDValue() {
		t.Fatalf("instance_id = %q", payload.InstanceID)
	}
	if payload.ShortHash != agentShortHash() {
		t.Fatalf("short_hash = %q", payload.ShortHash)
	}
}

// ---------------------------------------------------------------------------
// Preflight
// ---------------------------------------------------------------------------

func TestUpgradePreflight(t *testing.T) {
	harness := newUpgradeHarness(t)
	s := harness.server

	// A previous binary and its metadata exist.
	previousPath := harness.target + upgradePreviousSuffix
	writeTestFile(t, previousPath, "previous-agent-binary", 0o755)
	writeTestFile(t, harness.target+upgradePreviousMetaSuffix, `{"version":"v3.0.5+agent.202611010900"}`, 0o600)

	// A live nginx pid makes the read-only nginx snapshot observable.
	pidPath := filepath.Join(harness.confDir, "nginx.pid")
	writeTestFile(t, pidPath, strconv.Itoa(os.Getpid()), 0o644)

	restartScript := filepath.Join(t.TempDir(), "restart.sh")
	writeTestFile(t, restartScript, "#!/bin/sh\ntrue\n", 0o755)
	s.cfg.ServiceRestartCmd = restartScript

	recorder := doUpgradeRequest(s.handleUpgradePreflight, authMethodPaired, http.MethodGet, "/api/agent/upgrade", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	var preflight upgradePreflight
	if err := json.Unmarshal(recorder.Body.Bytes(), &preflight); err != nil {
		t.Fatalf("decode preflight: %v", err)
	}
	if preflight.Version != agentVersion() {
		t.Fatalf("version = %q", preflight.Version)
	}
	if preflight.ExPath != harness.target {
		t.Fatalf("ex_path = %q, want %q", preflight.ExPath, harness.target)
	}
	if preflight.OS != runtime.GOOS || preflight.Arch != runtime.GOARCH {
		t.Fatalf("os/arch = %s/%s", preflight.OS, preflight.Arch)
	}
	if preflight.PreviousPath != previousPath {
		t.Fatalf("previous_path = %q", preflight.PreviousPath)
	}
	if preflight.PreviousVersion != "v3.0.5+agent.202611010900" {
		t.Fatalf("previous_version = %q", preflight.PreviousVersion)
	}
	if !preflight.RollbackAvailable {
		t.Fatalf("rollback_available = false with a previous binary present")
	}
	if !preflight.WatchdogSupported {
		t.Fatalf("watchdog_supported = false")
	}
	if preflight.ServiceRestartCmd != restartScript || !preflight.RestartCmdAvailable {
		t.Fatalf("restart cmd = %q available=%v", preflight.ServiceRestartCmd, preflight.RestartCmdAvailable)
	}
	if !preflight.PairedOnly {
		t.Fatalf("paired_only = false")
	}
	if preflight.LegacyAllowed {
		t.Fatalf("legacy_allowed = true by default")
	}
	if preflight.Busy {
		t.Fatalf("busy = true on an idle agent")
	}
	if preflight.DiskFreeBytes == 0 {
		t.Fatalf("disk_free_bytes = 0")
	}
	if preflight.Nginx.PID != os.Getpid() || !preflight.Nginx.Running {
		t.Fatalf("nginx snapshot = %+v", preflight.Nginx)
	}
	if preflight.State != nil {
		t.Fatalf("state = %+v without an upgrade", preflight.State)
	}

	// Busy while a configuration/certificate apply lock is held.
	s.applyMu.Lock()
	busyRecorder := doUpgradeRequest(s.handleUpgradePreflight, authMethodPaired, http.MethodGet, "/api/agent/upgrade", nil)
	s.applyMu.Unlock()
	var busyPreflight upgradePreflight
	if err := json.Unmarshal(busyRecorder.Body.Bytes(), &busyPreflight); err != nil {
		t.Fatalf("decode preflight: %v", err)
	}
	if !busyPreflight.Busy {
		t.Fatalf("busy = false while the apply lock is held")
	}

	// The in-progress state is exposed in the preflight.
	state := &upgradeState{
		UpgradeID:   testUpgradeIDOne,
		Phase:       upgradePhaseReplaced,
		FromVersion: agentVersion(),
		ToVersion:   testUpgradeVersionOne,
		Deadline:    time.Now().Add(time.Minute),
	}
	if err := harness.manager.writeState(state); err != nil {
		t.Fatalf("write state: %v", err)
	}
	stateRecorder := doUpgradeRequest(s.handleUpgradePreflight, authMethodPaired, http.MethodGet, "/api/agent/upgrade", nil)
	var statePreflight upgradePreflight
	if err := json.Unmarshal(stateRecorder.Body.Bytes(), &statePreflight); err != nil {
		t.Fatalf("decode preflight: %v", err)
	}
	if statePreflight.State == nil || statePreflight.State.Phase != upgradePhaseReplaced ||
		statePreflight.State.UpgradeID != testUpgradeIDOne {
		t.Fatalf("state = %+v", statePreflight.State)
	}
}

// ---------------------------------------------------------------------------
// Authorization
// ---------------------------------------------------------------------------

func TestUpgradeRequiresPaired(t *testing.T) {
	harness := newUpgradeHarness(t)
	s := harness.server

	legacyRecorder := doUpgradeRequest(s.handleUpgradePreflight, authMethodLegacy, http.MethodGet,
		"/api/agent/upgrade", nil)
	if legacyRecorder.Code != http.StatusForbidden {
		t.Fatalf("legacy preflight status = %d, want 403", legacyRecorder.Code)
	}
	if body := decodeUpgradeError(t, legacyRecorder); body.Code != errUpgradeNotPaired {
		t.Fatalf("legacy preflight code = %d", body.Code)
	}

	body := validUpgradeBody(t, minUpgradeBinarySize)
	legacyPush := doUpgradeRequest(s.handleUpgradePush, authMethodLegacy, http.MethodPut,
		upgradePushTarget(testUpgradeVersionOne, sha256Hex(body), testUpgradeIDOne), body)
	if legacyPush.Code != http.StatusForbidden {
		t.Fatalf("legacy push status = %d, want 403", legacyPush.Code)
	}
	if harness.restartCount() != 0 {
		t.Fatalf("restart ran for a rejected request")
	}

	// The development switch accepts the legacy identity.
	s.cfg.AllowLegacyUpgrade = true
	allowed := doUpgradeRequest(s.handleUpgradePush, authMethodLegacy, http.MethodPut,
		upgradePushTarget(testUpgradeVersionOne, sha256Hex(body), testUpgradeIDOne), body)
	if allowed.Code != http.StatusAccepted {
		t.Fatalf("legacy-allowed push status = %d body=%s", allowed.Code, allowed.Body.String())
	}
}

// ---------------------------------------------------------------------------
// Validation / rejection matrix
// ---------------------------------------------------------------------------

func fakeELF(machine uint16, class byte, size int) []byte {
	buffer := make([]byte, size)
	copy(buffer, []byte{0x7f, 'E', 'L', 'F', class, 1, 1, 0})
	binary.LittleEndian.PutUint16(buffer[18:20], machine)
	return buffer
}

func TestUpgradeRejectsBadInput(t *testing.T) {
	validBody := validUpgradeBody(t, minUpgradeBinarySize)
	validDigest := sha256Hex(validBody)

	cases := []struct {
		name      string
		version   string
		digest    string
		upgradeID string
		body      []byte
		status    int
		code      int32
	}{
		{
			name: "invalid version", version: "not-a-version", digest: validDigest,
			upgradeID: testUpgradeIDOne, body: validBody, status: http.StatusBadRequest, code: errUpgradeInvalidParam,
		},
		{
			name: "version too long", version: "v" + strings.Repeat("1", 70), digest: validDigest,
			upgradeID: testUpgradeIDOne, body: validBody, status: http.StatusBadRequest, code: errUpgradeInvalidParam,
		},
		{
			name: "invalid sha256", version: testUpgradeVersionOne, digest: "abc",
			upgradeID: testUpgradeIDOne, body: validBody, status: http.StatusBadRequest, code: errUpgradeInvalidParam,
		},
		{
			name: "invalid upgrade id", version: testUpgradeVersionOne, digest: validDigest,
			upgradeID: "not-a-uuid", body: validBody, status: http.StatusBadRequest, code: errUpgradeInvalidParam,
		},
		{
			name: "sha256 mismatch", version: testUpgradeVersionOne, digest: sha256Hex([]byte("other")),
			upgradeID: testUpgradeIDOne, body: validBody, status: http.StatusBadRequest, code: errUpgradeDigest,
		},
		{
			name: "too small", version: testUpgradeVersionOne, digest: sha256Hex(validBody[:1024]),
			upgradeID: testUpgradeIDOne, body: validBody[:1024], status: http.StatusRequestEntityTooLarge, code: errUpgradeSize,
		},
		{
			name: "not an ELF", version: testUpgradeVersionOne, digest: sha256Hex(make([]byte, minUpgradeBinarySize)),
			upgradeID: testUpgradeIDOne, body: make([]byte, minUpgradeBinarySize),
			status: http.StatusUnsupportedMediaType, code: errUpgradeBadBinary,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			harness := newUpgradeHarness(t)
			harness.manager.verifyFn = nil
			target := upgradePushTarget(tc.version, tc.digest, tc.upgradeID)
			recorder := doUpgradeRequest(harness.server.handleUpgradePush, authMethodPaired,
				http.MethodPut, target, tc.body)
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", recorder.Code, tc.status, recorder.Body.String())
			}
			if body := decodeUpgradeError(t, recorder); body.Code != tc.code {
				t.Fatalf("code = %d, want %d (body %s)", body.Code, tc.code, recorder.Body.String())
			}
			if _, err := os.Stat(harness.target); err != nil {
				t.Fatalf("target binary disappeared: %v", err)
			}
			matches, _ := filepath.Glob(filepath.Join(harness.targetDir, upgradeStagingPrefix+"*"))
			if len(matches) != 0 {
				t.Fatalf("staged files leaked after rejection: %v", matches)
			}
		})
	}

	t.Run("body too large", func(t *testing.T) {
		harness := newUpgradeHarness(t)
		request := httptest.NewRequest(http.MethodPut,
			upgradePushTarget(testUpgradeVersionOne, validDigest, testUpgradeIDOne), bytes.NewReader(validBody))
		request.ContentLength = maxUpgradeBinarySize + 1
		request = request.WithContext(upgradeTestContext(authMethodPaired))
		recorder := httptest.NewRecorder()
		harness.server.handleUpgradePush(recorder, request)
		if recorder.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", recorder.Code)
		}
		if body := decodeUpgradeError(t, recorder); body.Code != errUpgradeSize {
			t.Fatalf("code = %d", body.Code)
		}
	})

	t.Run("wrong platform", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("ELF header validation does not apply to Windows builds")
		}
		switch runtime.GOARCH {
		case "amd64", "arm64", "386", "arm", "riscv64", "ppc64", "ppc64le",
			"s390x", "mips64", "mips64le", "loong64":
		default:
			t.Skipf("no ELF platform mapping for %s", runtime.GOARCH)
		}
		harness := newUpgradeHarness(t)
		// Keep the real verifier so the ELF header is inspected. A zero
		// machine and class matches no supported architecture.
		harness.manager.verifyFn = nil
		body := fakeELF(0, 0, minUpgradeBinarySize)
		recorder := harness.push(t, testUpgradeVersionOne, body, testUpgradeIDOne)
		if recorder.Code != http.StatusPreconditionFailed {
			t.Fatalf("status = %d, want 412 (body %s)", recorder.Code, recorder.Body.String())
		}
		if decoded := decodeUpgradeError(t, recorder); decoded.Code != errUpgradePlatform {
			t.Fatalf("code = %d", decoded.Code)
		}
	})

	t.Run("version check fails", func(t *testing.T) {
		harness := newUpgradeHarness(t)
		harness.manager.verifyFn = nil
		if runtime.GOOS != "linux" {
			t.Skip("needs a Linux ELF binary")
		}
		systemBinary, err := os.ReadFile("/bin/true")
		if err != nil {
			t.Skipf("/bin/true is unavailable: %v", err)
		}
		body := make([]byte, minUpgradeBinarySize)
		copy(body, systemBinary)
		recorder := harness.push(t, testUpgradeVersionOne, body, testUpgradeIDOne)
		if recorder.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("status = %d, want 415 (body %s)", recorder.Code, recorder.Body.String())
		}
		if decoded := decodeUpgradeError(t, recorder); decoded.Code != errUpgradeBadBinary {
			t.Fatalf("code = %d", decoded.Code)
		}
	})
}

// ---------------------------------------------------------------------------
// Staging, replacement and idempotency
// ---------------------------------------------------------------------------

func TestUpgradeStagesAtomically(t *testing.T) {
	harness := newUpgradeHarness(t)
	body := validUpgradeBody(t, minUpgradeBinarySize)

	recorder := harness.push(t, testUpgradeVersionOne, body, testUpgradeIDOne)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	var accepted upgradePushResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &accepted); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if accepted.UpgradeID != testUpgradeIDOne ||
		accepted.FromVersion != agentVersion() ||
		accepted.ToVersion != testUpgradeVersionOne ||
		accepted.StagedSHA256 != sha256Hex(body) ||
		accepted.PreviousPath != harness.target+upgradePreviousSuffix ||
		!accepted.RestartPending {
		t.Fatalf("unexpected acceptance payload: %+v", accepted)
	}

	// The staged file was renamed onto the target, mode 0755, exact content.
	replaced, err := os.ReadFile(harness.target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if !bytes.Equal(replaced, body) {
		t.Fatalf("target content does not match the uploaded binary")
	}
	info, err := os.Stat(harness.target)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("target mode = %v, want 0755", info.Mode().Perm())
	}
	matches, _ := filepath.Glob(filepath.Join(harness.targetDir, upgradeStagingPrefix+"*"))
	if len(matches) != 0 {
		t.Fatalf("staged files leaked: %v", matches)
	}

	// The previous binary is a hard-linked backup of the old content.
	previous, err := os.ReadFile(harness.target + upgradePreviousSuffix)
	if err != nil {
		t.Fatalf("read previous: %v", err)
	}
	if string(previous) != testOldAgentBinary {
		t.Fatalf("previous content = %q", previous)
	}
	metaRaw, err := os.ReadFile(harness.target + upgradePreviousMetaSuffix)
	if err != nil {
		t.Fatalf("read previous meta: %v", err)
	}
	var meta previousVersionMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatalf("decode previous meta: %v", err)
	}
	if meta.Version != agentVersion() || meta.SHA256 != sha256Hex([]byte(testOldAgentBinary)) {
		t.Fatalf("previous meta = %+v", meta)
	}
	if mode := fileMode(t, harness.target+upgradePreviousMetaSuffix); mode != 0o600 {
		t.Fatalf("previous meta mode = %v, want 0600", mode)
	}

	// State document.
	state, err := harness.manager.readState()
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if state == nil {
		t.Fatalf("state was not written")
	}
	if state.Phase != upgradePhaseReplaced || state.UpgradeID != testUpgradeIDOne ||
		state.FromVersion != agentVersion() || state.ToVersion != testUpgradeVersionOne ||
		state.SHA256 != sha256Hex(body) || state.TargetPath != harness.target ||
		state.PreviousPath != harness.target+upgradePreviousSuffix ||
		state.RestartCmd != harness.server.cfg.ServiceRestartCmd || state.Attempts != 1 {
		t.Fatalf("state = %+v", state)
	}
	if state.Deadline.Before(time.Now().Add(30 * time.Second)) {
		t.Fatalf("deadline = %v, want at least 30s in the future", state.Deadline)
	}
	if mode := fileMode(t, harness.manager.statePath()); mode != 0o600 {
		t.Fatalf("state mode = %v, want 0600", mode)
	}

	// The watchdog was spawned from the old binary before the rename.
	harness.spawnMu.Lock()
	spawnCount := harness.spawnCount
	spawnTarget := harness.spawnTarget
	spawnState := harness.spawnState
	harness.spawnMu.Unlock()
	if spawnCount != 1 || spawnTarget != harness.target || spawnState != harness.manager.statePath() {
		t.Fatalf("watchdog spawn = count %d target %q state %q", spawnCount, spawnTarget, spawnState)
	}

	// The service restart is the only external command scheduled.
	restartState := harness.waitRestart(t)
	if restartState.UpgradeID != testUpgradeIDOne || restartState.Phase != upgradePhaseReplaced {
		t.Fatalf("restart state = %+v", restartState)
	}

	// Audit order.
	events := readAuditEvents(t, filepath.Join(harness.dataDir, auditFileName))
	names := auditEventNames(events)
	wantNames := []string{auditUpgradeRequested, auditUpgradeStaged, auditUpgradeRestarted}
	if len(names) != len(wantNames) {
		t.Fatalf("audit events = %v, want %v", names, wantNames)
	}
	for index, want := range wantNames {
		if names[index] != want {
			t.Fatalf("audit events = %v, want %v", names, wantNames)
		}
	}
	first := events[0]
	if first.UpgradeID != testUpgradeIDOne || first.FromVersion != agentVersion() ||
		first.ToVersion != testUpgradeVersionOne || first.SHA256 != sha256Hex(body) ||
		first.CredentialID != "credential-test" || first.RemoteAddr == "" {
		t.Fatalf("upgrade_requested event = %+v", first)
	}

	// History JSONL records both transitions.
	historyRaw, err := os.ReadFile(filepath.Join(harness.dataDir, upgradeHistoryFileName))
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	if !strings.Contains(string(historyRaw), upgradePhaseReplaced) ||
		!strings.Contains(string(historyRaw), auditUpgradeStaged) {
		t.Fatalf("history = %s", historyRaw)
	}

	// Idempotent retry with the same id returns the same acceptance and does
	// not stage anything again.
	idempotent := harness.push(t, testUpgradeVersionOne, body, testUpgradeIDOne)
	if idempotent.Code != http.StatusAccepted {
		t.Fatalf("idempotent status = %d", idempotent.Code)
	}
	var repeated upgradePushResponse
	if err := json.Unmarshal(idempotent.Body.Bytes(), &repeated); err != nil {
		t.Fatalf("decode repeat: %v", err)
	}
	if repeated != accepted {
		t.Fatalf("idempotent response = %+v, want %+v", repeated, accepted)
	}
	if harness.restartCount() != 1 {
		t.Fatalf("idempotent retry triggered another restart")
	}

	// A different upgrade while one is in progress is rejected.
	conflict := harness.push(t, testUpgradeVersionTwo, body, testUpgradeIDTwo)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict status = %d", conflict.Code)
	}
	if decoded := decodeUpgradeError(t, conflict); decoded.Code != errUpgradeBusy {
		t.Fatalf("conflict code = %d", decoded.Code)
	}

	// Concurrent pushes: holding the manager lock turns the other request into
	// an immediate 409 instead of queueing it.
	harness.manager.mu.Lock()
	concurrent := harness.push(t, testUpgradeVersionTwo, body, testUpgradeIDThree)
	harness.manager.mu.Unlock()
	if concurrent.Code != http.StatusConflict {
		t.Fatalf("concurrent status = %d", concurrent.Code)
	}

	// Confirm clears the state and reports the read-only nginx snapshot.
	confirmRecorder := doUpgradeRequest(harness.server.handleUpgradeConfirm, authMethodPaired,
		http.MethodPost,
		"/api/agent/upgrade/confirm?upgrade_id="+testUpgradeIDOne+"&observed_version="+url.QueryEscape(testUpgradeVersionOne),
		nil)
	if confirmRecorder.Code != http.StatusOK {
		t.Fatalf("confirm status = %d body=%s", confirmRecorder.Code, confirmRecorder.Body.String())
	}
	var confirmed struct {
		Message string            `json:"message"`
		State   string            `json:"state"`
		Nginx   upgradeNginxState `json:"nginx"`
	}
	if err := json.Unmarshal(confirmRecorder.Body.Bytes(), &confirmed); err != nil {
		t.Fatalf("decode confirm: %v", err)
	}
	if confirmed.State != upgradePhaseConfirmed {
		t.Fatalf("confirm state = %q", confirmed.State)
	}
	if _, err := os.Stat(harness.manager.statePath()); !os.IsNotExist(err) {
		t.Fatalf("state file still exists after confirm: %v", err)
	}
	// A lost confirmation response can be retried without side effects. The
	// retry runs against the new binary, so this process reports its version.
	originalVersion := agentVersionValue
	agentVersionValue = testUpgradeVersionOne
	t.Cleanup(func() { agentVersionValue = originalVersion })
	t.Setenv("NGINX_UI_AGENT_VERSION", "")
	retryRecorder := doUpgradeRequest(harness.server.handleUpgradeConfirm, authMethodPaired,
		http.MethodPost,
		"/api/agent/upgrade/confirm?upgrade_id="+testUpgradeIDOne+"&observed_version="+url.QueryEscape(testUpgradeVersionOne),
		nil)
	if retryRecorder.Code != http.StatusOK {
		t.Fatalf("confirm retry status = %d", retryRecorder.Code)
	}
	events = readAuditEvents(t, filepath.Join(harness.dataDir, auditFileName))
	if names := auditEventNames(events); names[len(names)-1] != auditUpgradeConfirmed {
		t.Fatalf("last audit event = %v", names)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

// ---------------------------------------------------------------------------
// nginx must never be touched
// ---------------------------------------------------------------------------

func TestUpgradeDoesNotTouchNginx(t *testing.T) {
	harness := newUpgradeHarness(t)
	s := harness.server

	// Every way the agent could touch nginx now points at one marker script.
	// The injected test/reload seams are removed so a call would really run it.
	nginxMarker := filepath.Join(t.TempDir(), "nginx-invoked")
	nginxScript := filepath.Join(t.TempDir(), "nginx-control.sh")
	writeTestFile(t, nginxScript, "#!/bin/sh\necho \"$@\" >> \""+nginxMarker+"\"\n", 0o755)
	s.cfg.NginxSbinPath = nginxScript
	s.cfg.NginxTestConfigCmd = ""
	s.cfg.NginxReloadCmd = nginxScript
	s.cfg.NginxRestartCmd = nginxScript
	s.nginx.testFn = nil
	s.nginx.reloadFn = nil

	// The service restart script records its own marker; the upgrade path uses
	// the real detached dispatch, so only this command may appear.
	restartMarker := filepath.Join(t.TempDir(), "restart-invoked")
	restartScript := filepath.Join(t.TempDir(), "service-restart.sh")
	writeTestFile(t, restartScript, "#!/bin/sh\necho restart >> \""+restartMarker+"\"\n", 0o755)
	s.cfg.ServiceRestartCmd = restartScript
	harness.manager.restartFn = func(state *upgradeState) {
		runServiceRestartDetached(state.RestartCmd)
	}

	body := validUpgradeBody(t, minUpgradeBinarySize)
	recorder := harness.push(t, testUpgradeVersionOne, body, testUpgradeIDOne)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	state, err := harness.manager.readState()
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if state == nil || state.RestartCmd != restartScript {
		t.Fatalf("restart command = %+v, want %q", state, restartScript)
	}

	confirmRecorder := doUpgradeRequest(s.handleUpgradeConfirm, authMethodPaired,
		http.MethodPost,
		"/api/agent/upgrade/confirm?upgrade_id="+testUpgradeIDOne+"&observed_version="+url.QueryEscape(testUpgradeVersionOne),
		nil)
	if confirmRecorder.Code != http.StatusOK {
		t.Fatalf("confirm status = %d", confirmRecorder.Code)
	}

	waitForFileContent(t, restartMarker, "restart")
	if _, err := os.Stat(nginxMarker); err == nil {
		contents, _ := os.ReadFile(nginxMarker)
		t.Fatalf("the upgrade path invoked nginx: %s", contents)
	}
}

// waitForFileContent waits until path contains want, proving an asynchronous
// command side effect happened without a fixed sleep race.
func waitForFileContent(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && strings.Contains(string(raw), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw, err := os.ReadFile(path)
	t.Fatalf("file %s never contained %q: contents %q err %v", path, want, raw, err)
}

// ---------------------------------------------------------------------------
// Confirm mismatch and manual rollback
// ---------------------------------------------------------------------------

func TestUpgradeConfirmMismatchRollsBack(t *testing.T) {
	harness := newUpgradeHarness(t)
	body := validUpgradeBody(t, minUpgradeBinarySize)
	if recorder := harness.push(t, testUpgradeVersionTwo, body, testUpgradeIDOne); recorder.Code != http.StatusAccepted {
		t.Fatalf("push status = %d", recorder.Code)
	}
	harness.waitRestart(t)

	recorder := doUpgradeRequest(harness.server.handleUpgradeConfirm, authMethodPaired, http.MethodPost,
		"/api/agent/upgrade/confirm?upgrade_id="+testUpgradeIDOne+"&observed_version="+url.QueryEscape("v0.0.1+agent.old"),
		nil)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		Message  string `json:"message"`
		Rollback string `json:"rollback"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode mismatch response: %v", err)
	}
	if payload.Message != "version mismatch" || payload.Rollback != "scheduled" {
		t.Fatalf("mismatch payload = %+v", payload)
	}

	restored, err := os.ReadFile(harness.target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(restored) != testOldAgentBinary {
		t.Fatalf("target was not rolled back: %q", restored)
	}
	state, err := harness.manager.readState()
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if state == nil || state.Phase != upgradePhaseRolledBack {
		t.Fatalf("state = %+v", state)
	}
	restartState := harness.waitRestart(t)
	if restartState.Phase != upgradePhaseRolledBack {
		t.Fatalf("restart phase = %q", restartState.Phase)
	}
	events := readAuditEvents(t, filepath.Join(harness.dataDir, auditFileName))
	names := auditEventNames(events)
	found := false
	for _, name := range names {
		if name == auditUpgradeRolledBack {
			found = true
		}
	}
	if !found {
		t.Fatalf("no upgrade_rolled_back audit event: %v", names)
	}
}

func TestUpgradeManualRollback(t *testing.T) {
	harness := newUpgradeHarness(t)
	writeTestFile(t, harness.target+upgradePreviousSuffix, "previous-agent-binary", 0o755)

	recorder := doUpgradeRequest(harness.server.handleUpgradeRollback, authMethodPaired, http.MethodPost,
		"/api/agent/upgrade/rollback?upgrade_id="+testUpgradeIDOne, nil)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode rollback: %v", err)
	}
	if payload["rolling_back"] != true {
		t.Fatalf("rolling_back = %v", payload["rolling_back"])
	}
	restored, err := os.ReadFile(harness.target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(restored) != "previous-agent-binary" {
		t.Fatalf("target = %q", restored)
	}
	harness.waitRestart(t)

	// Without a previous binary the request is refused.
	empty := newUpgradeHarness(t)
	refused := doUpgradeRequest(empty.server.handleUpgradeRollback, authMethodPaired, http.MethodPost,
		"/api/agent/upgrade/rollback?upgrade_id="+testUpgradeIDOne, nil)
	if refused.Code != http.StatusConflict {
		t.Fatalf("refused status = %d, want 409", refused.Code)
	}
	if decoded := decodeUpgradeError(t, refused); decoded.Code != errUpgradeNoPrevious {
		t.Fatalf("refused code = %d", decoded.Code)
	}
}

// ---------------------------------------------------------------------------
// Boot reconciliation state machine
// ---------------------------------------------------------------------------

func TestUpgradeReconcileBoot(t *testing.T) {
	originalVersion := agentVersionValue
	t.Cleanup(func() { agentVersionValue = originalVersion })
	t.Setenv("NGINX_UI_AGENT_VERSION", "")
	agentVersionValue = "v3.0.6+agent.boot"

	newState := func(phase, toVersion string) *upgradeState {
		return &upgradeState{
			UpgradeID:    testUpgradeIDOne,
			Phase:        phase,
			FromVersion:  "v3.0.5+agent.boot",
			ToVersion:    toVersion,
			TargetPath:   filepath.Join(t.TempDir(), "nginx-ui-agent"),
			PreviousPath: filepath.Join(t.TempDir(), "nginx-ui-agent.previous"),
			Deadline:     time.Now().Add(time.Minute),
		}
	}

	t.Run("new version boots", func(t *testing.T) {
		harness := newUpgradeHarness(t)
		state := newState(upgradePhaseReplaced, "v3.0.6+agent.boot")
		if err := harness.manager.writeState(state); err != nil {
			t.Fatalf("write state: %v", err)
		}
		harness.manager.reconcileBoot(nil, "v3.0.6+agent.boot")
		updated, err := harness.manager.readState()
		if err != nil {
			t.Fatalf("read state: %v", err)
		}
		if updated == nil || updated.Phase != upgradePhaseBootOK {
			t.Fatalf("state = %+v, want boot_ok", updated)
		}
		events := readAuditEvents(t, filepath.Join(harness.dataDir, auditFileName))
		if names := auditEventNames(events); len(names) == 0 || names[0] != auditUpgradeBootOK {
			t.Fatalf("audit events = %v", names)
		}
	})

	t.Run("previous version boots", func(t *testing.T) {
		harness := newUpgradeHarness(t)
		state := newState(upgradePhaseReplaced, "v3.0.6+agent.boot")
		if err := harness.manager.writeState(state); err != nil {
			t.Fatalf("write state: %v", err)
		}
		harness.manager.reconcileBoot(nil, "v3.0.5+agent.boot")
		if updated, err := harness.manager.readState(); err != nil || updated != nil {
			t.Fatalf("state = %+v, err = %v; want cleared", updated, err)
		}
		events := readAuditEvents(t, filepath.Join(harness.dataDir, auditFileName))
		if names := auditEventNames(events); len(names) == 0 || names[0] != auditUpgradeRolledBack {
			t.Fatalf("audit events = %v", names)
		}
	})

	t.Run("staged state is abandoned", func(t *testing.T) {
		harness := newUpgradeHarness(t)
		state := newState(upgradePhaseStaged, "v3.0.6+agent.boot")
		writeTestFile(t, stagedBinaryPath(state.TargetPath, state.UpgradeID), "partial", 0o755)
		if err := harness.manager.writeState(state); err != nil {
			t.Fatalf("write state: %v", err)
		}
		harness.manager.reconcileBoot(nil, "v3.0.5+agent.boot")
		if _, err := os.Stat(stagedBinaryPath(state.TargetPath, state.UpgradeID)); !os.IsNotExist(err) {
			t.Fatalf("staged file was not cleaned up: %v", err)
		}
		if updated, err := harness.manager.readState(); err != nil || updated != nil {
			t.Fatalf("state = %+v, err = %v; want cleared", updated, err)
		}
	})

	t.Run("interrupted replacement leftovers are cleaned", func(t *testing.T) {
		harness := newUpgradeHarness(t)
		staleStaged := stagedBinaryPath(harness.target, testUpgradeIDTwo)
		displaced := harness.target + upgradeReplacedSuffix
		previous := harness.target + upgradePreviousSuffix
		meta := harness.target + upgradePreviousMetaSuffix
		writeTestFile(t, staleStaged, "partial", 0o755)
		writeTestFile(t, displaced, "broken-agent-binary", 0o755)
		writeTestFile(t, previous, "old-agent-binary", 0o755)
		writeTestFile(t, meta, `{"version":"v3.0.5+agent.old"}`, 0o600)

		harness.manager.reconcileBoot(nil, agentVersion())

		for _, path := range []string{staleStaged, displaced} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("leftover %s was not cleaned up: %v", path, err)
			}
		}
		if got := readTestFile(t, previous); got != "old-agent-binary" {
			t.Fatalf("rollback backup was modified: %q", got)
		}
		if _, err := os.Stat(meta); err != nil {
			t.Fatalf("rollback metadata was removed: %v", err)
		}
		if got := readTestFile(t, harness.target); got != testOldAgentBinary {
			t.Fatalf("target was modified: %q", got)
		}
		if entries, err := os.ReadDir(harness.targetDir); err == nil {
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), upgradeStagingPrefix) {
					t.Fatalf("staging leftover remains: %s", entry.Name())
				}
			}
		}
	})
}

// ---------------------------------------------------------------------------
// Windows upgrade paths that are pure string logic
// ---------------------------------------------------------------------------

func TestRestartCommandGuardAcceptsWindowsAgentService(t *testing.T) {
	command := strings.ToLower(`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -NonInteractive -Command Restart-Service -Name nginx-ui-agent -Force`)
	if restartCommandTouchesNginx(command) {
		t.Fatalf("nginx guard rejected the Windows agent service restart command")
	}
	if !restartCommandTouchesNginx("systemctl restart nginx") {
		t.Fatalf("nginx guard accepted a command that restarts nginx")
	}
}

func TestStagedBinaryPathUsesPlatformSuffix(t *testing.T) {
	got := stagedBinaryPath(filepath.Join("dir", "nginx-ui-agent"), testUpgradeIDOne)
	want := filepath.Join("dir", upgradeStagingPrefix+testUpgradeIDOne+stagedBinarySuffix)
	if got != want {
		t.Fatalf("stagedBinaryPath = %q, want %q", got, want)
	}
	if runtime.GOOS == "windows" && filepath.Ext(got) != ".exe" {
		t.Fatalf("staged path on Windows must end in .exe: %q", got)
	}
}
