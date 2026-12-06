package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	upgradeStateFileName   = "agent-upgrade.json"
	upgradeHistoryFileName = "agent-upgrade-history.jsonl"

	upgradePreviousSuffix     = ".previous"
	upgradePreviousMetaSuffix = ".previous.json"
	upgradeStagingPrefix      = ".nginx-ui-agent.new-"

	// upgradeVersionPattern is the only version shape the agent accepts. It is
	// the same shape the controller and the frontend use for upgrade targets
	// (design/certs-logs-upgrade.md §4.2.2).
	upgradeVersionPattern = `^v?\d+\.\d+\.\d+([-+][0-9A-Za-z.-]+)?$`

	maxUpgradeBinarySize = 64 << 20
	minUpgradeBinarySize = 1 << 20
	upgradeDiskHeadroom  = 8 << 20

	defaultUpgradeDeadlineSeconds = 120
	minUpgradeDeadlineSeconds     = 30
	maxUpgradeDeadlineSeconds     = 600

	upgradeVersionOutputPrefix = "nginx-ui-agent"

	// defaultServiceRestartCmd restarts only the agent service; the init script
	// shipped for OpenWrt manages the nginx-ui agent, never nginx itself
	// (resources/services/nginx-ui.openwrt).
	defaultServiceRestartCmd = "/etc/init.d/nginx-ui restart"
)

var upgradeVersionRE = regexp.MustCompile(upgradeVersionPattern)

// Upgrade state machine phases (design/certs-logs-upgrade.md §4.5.3).
const (
	upgradePhaseStaged     = "staged"
	upgradePhaseReplaced   = "replaced"
	upgradePhaseBootOK     = "boot_ok"
	upgradePhaseConfirmed  = "confirmed"
	upgradePhaseRolledBack = "rolled_back"
)

// Error codes for the cosy shaped agent upgrade errors (design appendix A.2).
const (
	errUpgradeInvalidParam = 51001
	errUpgradeDigest       = 51002
	errUpgradePlatform     = 51003
	errUpgradeSize         = 51004
	errUpgradeDisk         = 51005
	errUpgradeNotPaired    = 51006
	errUpgradeBusy         = 51007
	errUpgradeNoPrevious   = 51008
	errUpgradeRestartCmd   = 51009
	errUpgradeBadBinary    = 51010
	// errUpgradeTargetPath covers an executable path that does not exist or is
	// not writable. The design lists the 404 status without assigning a code;
	// this keeps it in the reserved "agent" scope.
	errUpgradeTargetPath = 51011
	errUpgradeInternal   = 50000
)

// upgradeState is the on-disk state document. It is written atomically to
// <DataDir>/agent-upgrade.json with 0600 permissions.
type upgradeState struct {
	UpgradeID    string    `json:"upgrade_id"`
	Phase        string    `json:"phase"`
	FromVersion  string    `json:"from_version"`
	ToVersion    string    `json:"to_version"`
	SHA256       string    `json:"sha256"`
	TargetPath   string    `json:"target_path"`
	PreviousPath string    `json:"previous_path"`
	RestartCmd   string    `json:"restart_cmd"`
	Deadline     time.Time `json:"deadline"`
	StartedAt    time.Time `json:"started_at"`
	Attempts     int       `json:"attempts"`
	Reason       string    `json:"reason,omitempty"`
}

// upgradeStateView is the subset GET /api/agent/upgrade exposes.
type upgradeStateView struct {
	UpgradeID   string    `json:"upgrade_id"`
	Phase       string    `json:"phase"`
	FromVersion string    `json:"from_version"`
	ToVersion   string    `json:"to_version"`
	Deadline    time.Time `json:"deadline"`
}

// previousVersionMeta is <ex_path>.previous.json: it keeps the version and
// digest of the binary currently stored in <ex_path>.previous so the preflight
// can report "previous_version" even after the state document was cleared.
type previousVersionMeta struct {
	Version   string    `json:"version"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

type upgradeNginxState struct {
	Running bool `json:"running"`
	PID     int  `json:"pid"`
}

type upgradePreflight struct {
	Version             string            `json:"version"`
	ExPath              string            `json:"ex_path"`
	OS                  string            `json:"os"`
	Arch                string            `json:"arch"`
	PreviousVersion     string            `json:"previous_version"`
	PreviousPath        string            `json:"previous_path"`
	RollbackAvailable   bool              `json:"rollback_available"`
	WatchdogSupported   bool              `json:"watchdog_supported"`
	ServiceRestartCmd   string            `json:"service_restart_cmd"`
	RestartCmdAvailable bool              `json:"restart_cmd_available"`
	PairedOnly          bool              `json:"paired_only"`
	LegacyAllowed       bool              `json:"legacy_allowed"`
	Busy                bool              `json:"busy"`
	DiskFreeBytes       uint64            `json:"disk_free_bytes"`
	Nginx               upgradeNginxState `json:"nginx"`
	State               *upgradeStateView `json:"state"`
}

type upgradePushResponse struct {
	Message        string `json:"message"`
	UpgradeID      string `json:"upgrade_id"`
	FromVersion    string `json:"from_version"`
	ToVersion      string `json:"to_version"`
	StagedSHA256   string `json:"staged_sha256"`
	PreviousPath   string `json:"previous_path"`
	RestartPending bool   `json:"restart_pending"`
}

// upgradeHTTPError carries the HTTP status and cosy error body of an upgrade
// failure.
type upgradeHTTPError struct {
	status  int
	code    int32
	message string
	params  []string
}

func (e *upgradeHTTPError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

func (e *upgradeHTTPError) write(w http.ResponseWriter) {
	writeJSON(w, e.status, &cosyError{
		Scope:   "agent",
		Code:    e.code,
		Message: e.message,
		Params:  e.params,
	})
}

func upgradeError(status int, code int32, message string, params ...string) *upgradeHTTPError {
	return &upgradeHTTPError{status: status, code: code, message: message, params: params}
}

var errNoUpgradePrevious = errors.New("no previous agent binary is available")

// upgradeManager owns the upgrade state machine for one agent process. Its
// mutex serialises state transitions; a push holds it from validation to the
// atomic rename so two uploads can never interleave.
type upgradeManager struct {
	cfg     *agentConfig
	dataDir string
	mu      sync.Mutex

	now func() time.Time

	// Seams used by unit tests. Production builds leave them nil.
	exePathFn       func() string
	verifyFn        func(path, version string) *upgradeHTTPError
	spawnWatchdogFn func(targetPath, statePath string) error
	restartFn       func(state *upgradeState)
	statfsFn        func(path string) (uint64, error)

	audit   *auditLogger
	history *jsonlWriter
}

func newUpgradeManager(cfg *agentConfig) *upgradeManager {
	dataDir := cfg.DataDir
	if dataDir == "" && cfg.ConfPath != "" {
		dataDir = filepath.Dir(cfg.ConfPath)
	}
	return &upgradeManager{
		cfg:       cfg,
		dataDir:   dataDir,
		now:       time.Now,
		statfsFn:  diskFreeBytes,
		exePathFn: executablePath,
		audit:     newAuditLogger(filepath.Join(dataDir, auditFileName)),
		history:   newJSONLWriter(filepath.Join(dataDir, upgradeHistoryFileName)),
	}
}

func (m *upgradeManager) statePath() string {
	return filepath.Join(m.dataDir, upgradeStateFileName)
}

func (m *upgradeManager) executablePath() string {
	if m.exePathFn != nil {
		return m.exePathFn()
	}
	return executablePath()
}

func (m *upgradeManager) readState() (*upgradeState, error) {
	return readUpgradeStateFile(m.statePath())
}

func (m *upgradeManager) writeState(state *upgradeState) error {
	return writeUpgradeStateFile(m.statePath(), state)
}

func (m *upgradeManager) clearState() error {
	err := os.Remove(m.statePath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (m *upgradeManager) appendHistory(event string, state *upgradeState) {
	entry := struct {
		Time  time.Time     `json:"time"`
		Event string        `json:"event"`
		State *upgradeState `json:"state"`
	}{Time: m.now(), Event: event, State: state}
	_ = m.history.append(entry)
}

func (m *upgradeManager) auditState(event string, state *upgradeState, reason string) {
	entry := auditEvent{Time: m.now(), Event: event, Reason: reason}
	if state != nil {
		entry.UpgradeID = state.UpgradeID
		entry.FromVersion = state.FromVersion
		entry.ToVersion = state.ToVersion
		entry.SHA256 = state.SHA256
	}
	_ = m.audit.write(entry)
}

func (m *upgradeManager) auditRequest(event string, p *principal, r *http.Request, state *upgradeState, reason string) {
	entry := auditEvent{Time: m.now(), Event: event, Reason: reason}
	if p != nil {
		entry.CredentialID = p.CredentialID
	}
	if r != nil {
		entry.RemoteAddr = r.RemoteAddr
	}
	if state != nil {
		entry.UpgradeID = state.UpgradeID
		entry.FromVersion = state.FromVersion
		entry.ToVersion = state.ToVersion
		entry.SHA256 = state.SHA256
	}
	_ = m.audit.write(entry)
}

func (m *upgradeManager) auditRejected(p *principal, r *http.Request, reason string) {
	m.auditRequest(auditUpgradeRejected, p, r, nil, reason)
}

// verifyStaged applies the platform and --version checks to a staged binary.
func (m *upgradeManager) verifyStaged(path, version string) *upgradeHTTPError {
	if m.verifyFn != nil {
		return m.verifyFn(path, version)
	}
	return verifyStagedBinary(path, version)
}

// spawnWatchdog starts the detached watchdog from the old binary. It is called
// before the atomic rename, so the watchdog is always the old binary.
func (m *upgradeManager) spawnWatchdog(targetPath, statePath string) error {
	if m.spawnWatchdogFn != nil {
		return m.spawnWatchdogFn(targetPath, statePath)
	}
	return spawnUpgradeWatchdog(targetPath, statePath, m.cfg.ConfPath)
}

// scheduleRestart stops the current agent service after the response was
// flushed. It is always asynchronous: the restart command usually terminates
// this process. Tests inject restartFn.
func (m *upgradeManager) scheduleRestart(state *upgradeState) {
	if m.restartFn != nil {
		go m.restartFn(state)
		return
	}
	go func() {
		// Give the HTTP server a moment to deliver the flushed 202 to the
		// controller before the service stops.
		time.Sleep(100 * time.Millisecond)
		runServiceRestartDetached(state.RestartCmd)
	}()
}

// rollbackToPrevious atomically restores <ex_path>.previous over the target.
// The caller holds m.mu and must schedule the restart afterwards.
func (m *upgradeManager) rollbackToPrevious(state *upgradeState, reason string) error {
	targetPath := state.TargetPath
	if targetPath == "" {
		targetPath = m.executablePath()
	}
	previousPath := state.PreviousPath
	if previousPath == "" {
		previousPath = targetPath + upgradePreviousSuffix
	}
	info, err := os.Stat(previousPath)
	if err != nil || info.IsDir() {
		return errNoUpgradePrevious
	}
	if err := os.Rename(previousPath, targetPath); err != nil {
		// A cross-device or otherwise failing rename still gets a best-effort
		// copy, keeping the documented guarantee even on unusual mounts.
		if copyErr := copyFile(previousPath, targetPath, 0o755); copyErr != nil {
			return fmt.Errorf("restore previous binary: %w", copyErr)
		}
		_ = os.Remove(previousPath)
	}
	// The backup is consumed; its metadata no longer describes a rollback
	// target.
	_ = os.Remove(targetPath + upgradePreviousMetaSuffix)
	syncDir(filepath.Dir(targetPath))

	state.Phase = upgradePhaseRolledBack
	state.Reason = reason
	_ = m.writeState(state)
	m.appendHistory(auditUpgradeRolledBack, state)
	m.auditState(auditUpgradeRolledBack, state, reason)
	return nil
}

// reconcileBoot inspects the state document at startup: a new binary that
// booted with the target version marks boot_ok; a process still running the
// previous version means the watchdog already rolled back (design §4.5.3).
func (m *upgradeManager) reconcileBoot(logger *log.Logger, currentVersion string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	state, err := m.readState()
	if err != nil {
		if logger != nil {
			logger.Printf("agent upgrade: cannot read state file %s: %v", m.statePath(), err)
		}
		return
	}
	if state == nil {
		return
	}

	switch state.Phase {
	case upgradePhaseReplaced, upgradePhaseBootOK, upgradePhaseStaged:
		if state.ToVersion != "" && currentVersion == state.ToVersion {
			if state.Phase == upgradePhaseBootOK {
				return
			}
			state.Phase = upgradePhaseBootOK
			_ = m.writeState(state)
			m.appendHistory(auditUpgradeBootOK, state)
			m.auditState(auditUpgradeBootOK, state, "")
			if logger != nil {
				logger.Printf("agent upgrade %s booted as %s", state.UpgradeID, currentVersion)
			}
			return
		}
		reason := "agent restarted with the previous version"
		if state.Phase == upgradePhaseStaged {
			reason = "agent restarted before the replacement completed"
		}
		_ = os.Remove(stagedBinaryPath(state.TargetPath, state.UpgradeID))
		state.Phase = upgradePhaseRolledBack
		state.Reason = reason
		m.appendHistory(auditUpgradeRolledBack, state)
		m.auditState(auditUpgradeRolledBack, state, reason)
		_ = m.clearState()
		if logger != nil {
			logger.Printf("agent upgrade %s: %s; state cleared", state.UpgradeID, reason)
		}
	case upgradePhaseConfirmed:
		_ = m.clearState()
	case upgradePhaseRolledBack:
		// Terminal rolled_back state is kept for the controller to display.
	}
}

func terminalUpgradePhase(phase string) bool {
	return phase == upgradePhaseConfirmed || phase == upgradePhaseRolledBack
}

func readUpgradeStateFile(path string) (*upgradeState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil
	}
	var state upgradeState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

func writeUpgradeStateFile(path string, state *upgradeState) error {
	return writeJSONFileAtomic(path, state, 0o600)
}

func writeJSONFileAtomic(path string, value any, mode os.FileMode) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func readPreviousVersionMeta(path string) (*previousVersionMeta, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var meta previousVersionMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

func stagedBinaryPath(targetPath, upgradeID string) string {
	return filepath.Join(filepath.Dir(targetPath), upgradeStagingPrefix+upgradeID)
}

// ---------------------------------------------------------------------------
// Preflight
// ---------------------------------------------------------------------------

// upgradePrincipal accepts paired Ed25519 identities. The legacy shared secret
// is only accepted when the agent is explicitly configured for development.
func (s *server) upgradePrincipal(r *http.Request) (*principal, bool) {
	p, ok := principalFromContext(r.Context())
	if !ok || p == nil {
		return nil, false
	}
	switch p.AuthMethod {
	case authMethodPaired:
		return p, true
	case authMethodLegacy:
		if s.cfg.AllowLegacyUpgrade {
			return p, true
		}
	}
	return nil, false
}

func writeUpgradeForbidden(w http.ResponseWriter) {
	upgradeError(http.StatusForbidden, errUpgradeNotPaired,
		"agent upgrade requires a paired controller").write(w)
}

func writeUpgradeBusy(w http.ResponseWriter) {
	upgradeError(http.StatusConflict, errUpgradeBusy,
		"another agent upgrade or nginx control operation is running").write(w)
}

// upgradeBusy reports whether an nginx control operation or a configuration /
// certificate apply is currently holding the agent. The apply lock is probed
// with TryLock so the preflight never waits behind a long transaction.
func (s *server) upgradeBusy() bool {
	if !s.applyMu.TryLock() {
		return true
	}
	s.applyMu.Unlock()

	s.nginx.controlMu.Lock()
	defer s.nginx.controlMu.Unlock()
	if s.nginx.reloadBusy {
		return true
	}
	return s.nginx.control != nil && s.nginx.control.State == "running"
}

func (s *server) buildUpgradePreflight(m *upgradeManager) upgradePreflight {
	exPath := m.executablePath()
	previousPath := ""
	if exPath != "" {
		previousPath = exPath + upgradePreviousSuffix
	}
	payload := upgradePreflight{
		Version:             agentVersion(),
		ExPath:              exPath,
		OS:                  runtime.GOOS,
		Arch:                runtime.GOARCH,
		PreviousPath:        previousPath,
		WatchdogSupported:   true,
		ServiceRestartCmd:   strings.TrimSpace(s.cfg.ServiceRestartCmd),
		RestartCmdAvailable: restartCommandAvailable(s.cfg.ServiceRestartCmd),
		PairedOnly:          true,
		LegacyAllowed:       s.cfg.AllowLegacyUpgrade,
		Busy:                s.upgradeBusy(),
		Nginx: upgradeNginxState{
			Running: s.nginx.isRunning(),
			PID:     s.nginx.pid(),
		},
	}
	if previousPath != "" {
		if info, err := os.Stat(previousPath); err == nil && !info.IsDir() {
			payload.RollbackAvailable = true
		}
		if meta, err := readPreviousVersionMeta(exPath + upgradePreviousMetaSuffix); err == nil && meta != nil {
			payload.PreviousVersion = meta.Version
		}
	}
	diskDir := m.dataDir
	if exPath != "" {
		diskDir = filepath.Dir(exPath)
	}
	if m.statfsFn != nil {
		if free, err := m.statfsFn(diskDir); err == nil {
			payload.DiskFreeBytes = free
		}
	}
	if state, err := m.readState(); err == nil && state != nil {
		payload.State = &upgradeStateView{
			UpgradeID:   state.UpgradeID,
			Phase:       state.Phase,
			FromVersion: state.FromVersion,
			ToVersion:   state.ToVersion,
			Deadline:    state.Deadline,
		}
	}
	return payload
}

func (s *server) handleUpgradePreflight(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.upgradePrincipal(r); !ok {
		writeUpgradeForbidden(w)
		return
	}
	writeJSON(w, http.StatusOK, s.buildUpgradePreflight(s.upgradeManager()))
}

// ---------------------------------------------------------------------------
// Push
// ---------------------------------------------------------------------------

func validateUpgradeQuery(version, digest, upgradeID string) *upgradeHTTPError {
	if version == "" || len(version) > 64 || !upgradeVersionRE.MatchString(version) {
		return upgradeError(http.StatusBadRequest, errUpgradeInvalidParam,
			"invalid upgrade version {0}", strconv.Quote(version))
	}
	if len(digest) != sha256.Size*2 || !isLowerHex(digest) {
		return upgradeError(http.StatusBadRequest, errUpgradeInvalidParam,
			"sha256 must be 64 hexadecimal characters")
	}
	if !isUUID(upgradeID) {
		return upgradeError(http.StatusBadRequest, errUpgradeInvalidParam,
			"upgrade_id must be a UUID")
	}
	return nil
}

func isLowerHex(value string) bool {
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func (s *server) handleUpgradePush(w http.ResponseWriter, r *http.Request) {
	verified, ok := s.upgradePrincipal(r)
	if !ok {
		writeUpgradeForbidden(w)
		return
	}

	query := r.URL.Query()
	version := strings.TrimSpace(query.Get("version"))
	digest := strings.ToLower(strings.TrimSpace(query.Get("sha256")))
	upgradeID := strings.TrimSpace(query.Get("upgrade_id"))

	m := s.upgradeManager()
	if herr := validateUpgradeQuery(version, digest, upgradeID); herr != nil {
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}

	// A push owns the manager lock for its whole lifetime. TryLock turns a
	// concurrent push into an immediate 409 instead of queueing it.
	if !m.mu.TryLock() {
		writeUpgradeBusy(w)
		return
	}
	defer m.mu.Unlock()

	existing, stateErr := m.readState()
	if stateErr == nil && existing != nil {
		if existing.UpgradeID == upgradeID {
			switch existing.Phase {
			case upgradePhaseStaged, upgradePhaseReplaced, upgradePhaseBootOK, upgradePhaseConfirmed:
				// Idempotent retry: report the accepted upgrade without
				// writing anything again.
				writeUpgradeAccepted(w, existing)
				return
			}
		} else if !terminalUpgradePhase(existing.Phase) {
			m.auditRejected(verified, r, "another agent upgrade is already in progress")
			writeUpgradeBusy(w)
			return
		}
	}
	if s.upgradeBusy() {
		m.auditRejected(verified, r, "agent is busy with an nginx control or apply operation")
		writeUpgradeBusy(w)
		return
	}

	fromVersion := agentVersion()
	m.auditRequest(auditUpgradeRequested, verified, r, &upgradeState{
		UpgradeID: upgradeID, FromVersion: fromVersion, ToVersion: version, SHA256: digest,
	}, "")

	targetPath := m.executablePath()
	if targetPath == "" {
		herr := upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"agent executable path is unavailable")
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	if info, err := os.Stat(targetPath); err != nil || info.IsDir() {
		herr := upgradeError(http.StatusNotFound, errUpgradeTargetPath,
			"agent executable path is not available")
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	targetDir := filepath.Dir(targetPath)

	bodySize := r.ContentLength
	if bodySize > maxUpgradeBinarySize {
		herr := upgradeError(http.StatusRequestEntityTooLarge, errUpgradeSize,
			"agent binary is too large: limit is 64MiB")
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	if bodySize >= 0 && bodySize < minUpgradeBinarySize {
		herr := upgradeError(http.StatusRequestEntityTooLarge, errUpgradeSize,
			"agent binary is too small: minimum is 1MiB")
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	reserved := bodySize
	if reserved < 0 {
		reserved = maxUpgradeBinarySize
	}
	if m.statfsFn != nil {
		if free, err := m.statfsFn(targetDir); err == nil && free < uint64(reserved)+upgradeDiskHeadroom {
			herr := upgradeError(http.StatusInsufficientStorage, errUpgradeDisk,
				"not enough free disk space for the agent upgrade")
			m.auditRejected(verified, r, herr.message)
			herr.write(w)
			return
		}
	}

	stagedPath := stagedBinaryPath(targetPath, upgradeID)
	_ = os.Remove(stagedPath)
	file, err := os.OpenFile(stagedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		status := http.StatusInternalServerError
		code := int32(errUpgradeInternal)
		if errors.Is(err, os.ErrPermission) {
			status = http.StatusNotFound
			code = errUpgradeTargetPath
		}
		herr := upgradeError(status, code, "cannot stage the agent binary: {0}", err.Error())
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}

	written, stagedDigest, copyErr := writeUpgradeBody(file, r.Body)
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(stagedPath)
		herr := upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot write the staged agent binary: {0}", firstUpgradeError(copyErr, closeErr))
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	if written < minUpgradeBinarySize || written > maxUpgradeBinarySize {
		_ = os.Remove(stagedPath)
		herr := upgradeError(http.StatusRequestEntityTooLarge, errUpgradeSize,
			"agent binary size {0} is outside 1MiB-64MiB", strconv.FormatInt(written, 10))
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	if hex.EncodeToString(stagedDigest) != digest {
		_ = os.Remove(stagedPath)
		herr := upgradeError(http.StatusBadRequest, errUpgradeDigest,
			"uploaded binary sha256 does not match the request")
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	if err := os.Chmod(stagedPath, 0o755); err != nil {
		_ = os.Remove(stagedPath)
		herr := upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot make the staged agent binary executable: {0}", err.Error())
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	if herr := m.verifyStaged(stagedPath, version); herr != nil {
		_ = os.Remove(stagedPath)
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}

	// Back up the running binary next to itself. A hard link keeps the backup
	// free; filesystems without hard links fall back to a copy.
	previousPath := targetPath + upgradePreviousSuffix
	previousMetaPath := targetPath + upgradePreviousMetaSuffix
	oldDigest, oldSize, _ := fileSHA256(targetPath)
	_ = os.Remove(previousPath)
	if err := os.Link(targetPath, previousPath); err != nil {
		if copyErr := copyFile(targetPath, previousPath, 0o755); copyErr != nil {
			_ = os.Remove(stagedPath)
			herr := upgradeError(http.StatusInternalServerError, errUpgradeInternal,
				"cannot back up the current agent binary: {0}", copyErr.Error())
			m.auditRejected(verified, r, herr.message)
			herr.write(w)
			return
		}
	}
	backupMeta := previousVersionMeta{
		Version:   fromVersion,
		SHA256:    oldDigest,
		Size:      oldSize,
		CreatedAt: m.now(),
	}
	// Metadata is advisory; a failure here must not strand a valid backup.
	_ = writeJSONFileAtomic(previousMetaPath, &backupMeta, 0o600)

	state := &upgradeState{
		UpgradeID:    upgradeID,
		Phase:        upgradePhaseStaged,
		FromVersion:  fromVersion,
		ToVersion:    version,
		SHA256:       digest,
		TargetPath:   targetPath,
		PreviousPath: previousPath,
		RestartCmd:   strings.TrimSpace(s.cfg.ServiceRestartCmd),
		Deadline:     m.now().Add(s.cfg.upgradeDeadline()),
		StartedAt:    m.now(),
		Attempts:     1,
	}
	if err := m.writeState(state); err != nil {
		_ = os.Remove(stagedPath)
		herr := upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot write the upgrade state: {0}", err.Error())
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	m.appendHistory(auditUpgradeStaged, state)
	m.auditState(auditUpgradeStaged, state, "")

	// The watchdog must exist before the replacement so a crash between the
	// rename and the first health check is still recovered.
	if err := m.spawnWatchdog(targetPath, m.statePath()); err != nil {
		state.Phase = upgradePhaseRolledBack
		state.Reason = "failed to start the upgrade watchdog"
		_ = m.writeState(state)
		m.appendHistory(auditUpgradeRejected, state)
		_ = os.Remove(stagedPath)
		herr := upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot start the upgrade watchdog: {0}", err.Error())
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}

	if err := os.Rename(stagedPath, targetPath); err != nil {
		state.Phase = upgradePhaseRolledBack
		state.Reason = "failed to replace the agent binary"
		_ = m.writeState(state)
		m.appendHistory(auditUpgradeRejected, state)
		_ = os.Remove(stagedPath)
		herr := upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot replace the agent binary: {0}", err.Error())
		m.auditRejected(verified, r, herr.message)
		herr.write(w)
		return
	}
	syncDir(targetDir)

	state.Phase = upgradePhaseReplaced
	_ = m.writeState(state)
	m.appendHistory(upgradePhaseReplaced, state)

	writeUpgradeAccepted(w, state)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	m.auditState(auditUpgradeRestarted, state, "")
	m.scheduleRestart(state)
}

func writeUpgradeAccepted(w http.ResponseWriter, state *upgradeState) {
	writeJSON(w, http.StatusAccepted, upgradePushResponse{
		Message:        "ok",
		UpgradeID:      state.UpgradeID,
		FromVersion:    state.FromVersion,
		ToVersion:      state.ToVersion,
		StagedSHA256:   state.SHA256,
		PreviousPath:   state.PreviousPath,
		RestartPending: true,
	})
}

var errUpgradeBodyTooLarge = errors.New("agent binary is too large")

// writeUpgradeBody streams the request body into the staged file in 64KiB
// chunks while hashing it, so no second copy of the binary is allocated.
func writeUpgradeBody(file *os.File, body io.Reader) (int64, []byte, error) {
	hasher := sha256.New()
	buffer := make([]byte, 64*1024)
	var total int64
	for {
		n, readErr := body.Read(buffer)
		if n > 0 {
			total += int64(n)
			if total > maxUpgradeBinarySize {
				return total, nil, errUpgradeBodyTooLarge
			}
			if _, err := file.Write(buffer[:n]); err != nil {
				return total, nil, err
			}
			_, _ = hasher.Write(buffer[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return total, nil, readErr
		}
	}
	return total, hasher.Sum(nil), nil
}

// ---------------------------------------------------------------------------
// Confirm / rollback
// ---------------------------------------------------------------------------

func (s *server) handleUpgradeConfirm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.upgradePrincipal(r); !ok {
		writeUpgradeForbidden(w)
		return
	}
	upgradeID := strings.TrimSpace(r.URL.Query().Get("upgrade_id"))
	observed := strings.TrimSpace(r.URL.Query().Get("observed_version"))

	m := s.upgradeManager()
	m.mu.Lock()
	defer m.mu.Unlock()

	state, err := m.readState()
	if err != nil {
		upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot read the upgrade state").write(w)
		return
	}
	if state == nil {
		// A lost confirmation response must be retryable: when the reported
		// version is the one this process runs, there is nothing left to do.
		if observed == "" || observed == agentVersion() {
			writeJSON(w, http.StatusOK, map[string]any{
				"message": "ok",
				"state":   upgradePhaseConfirmed,
				"nginx":   s.upgradeNginxSnapshot(),
			})
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{"message": "version mismatch"})
		return
	}
	if upgradeID != "" && state.UpgradeID != upgradeID {
		upgradeError(http.StatusNotFound, errUpgradeInvalidParam,
			"no upgrade with id {0}", strconv.Quote(upgradeID)).write(w)
		return
	}

	if observed != state.ToVersion {
		if err := m.rollbackToPrevious(state, "confirm observed version mismatch"); err != nil {
			upgradeError(http.StatusConflict, errUpgradeNoPrevious,
				"version mismatch and no previous binary is available").write(w)
			return
		}
		writeJSON(w, http.StatusConflict, map[string]any{
			"message":  "version mismatch",
			"rollback": "scheduled",
		})
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		m.scheduleRestart(state)
		return
	}

	state.Phase = upgradePhaseConfirmed
	m.appendHistory(auditUpgradeConfirmed, state)
	m.auditState(auditUpgradeConfirmed, state, "")
	if err := m.clearState(); err != nil {
		upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"upgrade confirmed but the state file could not be cleared").write(w)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"message": "ok",
		"state":   upgradePhaseConfirmed,
		"nginx":   s.upgradeNginxSnapshot(),
	})
}

func (s *server) handleUpgradeRollback(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.upgradePrincipal(r); !ok {
		writeUpgradeForbidden(w)
		return
	}
	upgradeID := strings.TrimSpace(r.URL.Query().Get("upgrade_id"))

	m := s.upgradeManager()
	m.mu.Lock()
	defer m.mu.Unlock()

	state, err := m.readState()
	if err != nil {
		upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot read the upgrade state").write(w)
		return
	}
	if state == nil {
		targetPath := m.executablePath()
		state = &upgradeState{
			UpgradeID:    upgradeID,
			Phase:        upgradePhaseReplaced,
			TargetPath:   targetPath,
			PreviousPath: targetPath + upgradePreviousSuffix,
			ToVersion:    agentVersion(),
			RestartCmd:   strings.TrimSpace(s.cfg.ServiceRestartCmd),
		}
	} else if upgradeID != "" && state.UpgradeID != upgradeID {
		upgradeError(http.StatusNotFound, errUpgradeInvalidParam,
			"no upgrade with id {0}", strconv.Quote(upgradeID)).write(w)
		return
	}

	if err := m.rollbackToPrevious(state, "manual rollback requested"); err != nil {
		upgradeError(http.StatusConflict, errUpgradeNoPrevious,
			"no previous agent binary is available").write(w)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"rolling_back": true})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	m.scheduleRestart(state)
}

func (s *server) upgradeNginxSnapshot() upgradeNginxState {
	return upgradeNginxState{Running: s.nginx.isRunning(), PID: s.nginx.pid()}
}

// ---------------------------------------------------------------------------
// Service restart
// ---------------------------------------------------------------------------

// forbiddenRestartFragments are nginx-touching fragments a service restart
// command must never contain in any position (CONTRACT.md §8).
var forbiddenRestartFragments = []string{
	"nginx -s",
	"reload",
}

// forbiddenNginxWordPatterns only match when "nginx" is a complete word. The
// nginx-ui agent service is named "nginx-ui" (or "nginx-ui-agent"), so
// "systemctl restart nginx-ui" must pass while "systemctl restart nginx" is
// refused (lead ruling on task-17).
var forbiddenNginxWordPatterns = []string{
	"restart nginx",
	"service nginx",
	"init.d/nginx",
}

// nginxWordBoundary reports whether char terminates the nginx word. A trailing
// "-" or an alphanumeric character means the word is really "nginx-ui" or
// "nginxX", which is a different service.
func nginxWordBoundary(char byte) bool {
	switch char {
	case ' ', '\t', '\n', '\r', ';', '&', '|', '\'', '"':
		return true
	default:
		return false
	}
}

// restartCommandTouchesNginx is the pure nginx guard used by
// validateServiceRestartCmd. It assumes the command is already lower cased.
func restartCommandTouchesNginx(command string) bool {
	for _, fragment := range forbiddenRestartFragments {
		if strings.Contains(command, fragment) {
			return true
		}
	}
	for _, pattern := range forbiddenNginxWordPatterns {
		remaining := command
		for {
			index := strings.Index(remaining, pattern)
			if index < 0 {
				break
			}
			end := index + len(pattern)
			if end == len(remaining) || nginxWordBoundary(remaining[end]) {
				return true
			}
			// "nginx-ui" (or "nginxX") is not nginx; keep scanning the rest.
			remaining = remaining[end:]
		}
	}
	return false
}

// validateServiceRestartCmd rejects commands that could touch nginx. A valid
// command is an absolute executable followed by arguments.
func validateServiceRestartCmd(command string) error {
	command = strings.TrimSpace(command)
	if command == "" {
		return errors.New("service restart command is empty")
	}
	fields := strings.Fields(command)
	if len(fields) == 0 || !filepath.IsAbs(fields[0]) {
		return errors.New("service restart command must start with an absolute path")
	}
	lower := strings.ToLower(command)
	if restartCommandTouchesNginx(lower) {
		return fmt.Errorf("service restart command must not touch nginx: %q", command)
	}
	return nil
}

func restartCommandAvailable(command string) bool {
	if validateServiceRestartCmd(command) != nil {
		return false
	}
	fields := strings.Fields(command)
	info, err := os.Stat(fields[0])
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}

// enforceServiceRestartGuard refuses a dangerous restart command instead of
// failing at upgrade time. The agent keeps running; upgrades fall back to
// exiting so procd can respawn the service.
func enforceServiceRestartGuard(logger *log.Logger, cfg *agentConfig) {
	command := strings.TrimSpace(cfg.ServiceRestartCmd)
	if command == "" {
		return
	}
	if err := validateServiceRestartCmd(command); err != nil {
		logger.Printf("WARNING: refusing [node] ServiceRestartCmd %q: %v", command, err)
		logger.Printf("WARNING: agent upgrades will exit so procd can respawn the service")
		cfg.ServiceRestartCmd = ""
	}
}

// runServiceRestartDetached runs the restart command in its own session so
// procd stopping the old agent does not kill it. If no usable command exists,
// the process exits and lets procd's respawn bring it back.
func runServiceRestartDetached(restartCmd string) {
	restartCmd = strings.TrimSpace(restartCmd)
	if restartCmd == "" || validateServiceRestartCmd(restartCmd) != nil {
		os.Exit(0)
	}
	process := exec.Command("/bin/sh", "-c", restartCmd)
	process.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := process.Start(); err != nil {
		os.Exit(0)
	}
	go func() { _ = process.Wait() }()
}

// spawnUpgradeWatchdog starts "<old binary> upgrade-watchdog --state <state>".
func spawnUpgradeWatchdog(targetPath, statePath, confPath string) error {
	args := []string{upgradeWatchdogSubcommand, "--state", statePath}
	if strings.TrimSpace(confPath) != "" {
		args = append(args, "--config", confPath)
	}
	command := exec.Command(targetPath, args...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devNull, _ := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if devNull != nil {
		command.Stdin = devNull
		command.Stdout = devNull
		command.Stderr = devNull
	}
	err := command.Start()
	if devNull != nil {
		_ = devNull.Close()
	}
	if err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}

// ---------------------------------------------------------------------------
// Binary checks
// ---------------------------------------------------------------------------

type elfPlatform struct {
	machine uint16
	class   byte
}

var elfPlatforms = map[string]elfPlatform{
	"amd64":    {62, 2},
	"arm64":    {183, 2},
	"386":      {3, 1},
	"arm":      {40, 1},
	"riscv64":  {243, 2},
	"ppc64":    {21, 2},
	"ppc64le":  {21, 2},
	"s390x":    {22, 2},
	"mips64":   {8, 2},
	"mips64le": {10, 2},
	"loong64":  {258, 2},
}

func checkStagedELF(path string) *upgradeHTTPError {
	file, err := os.Open(path)
	if err != nil {
		return upgradeError(http.StatusInternalServerError, errUpgradeInternal,
			"cannot read the staged binary: {0}", err.Error())
	}
	defer file.Close()

	header := make([]byte, 64)
	if _, err := io.ReadFull(file, header); err != nil {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded file is not an ELF binary")
	}
	if header[0] != 0x7f || header[1] != 'E' || header[2] != 'L' || header[3] != 'F' {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded file is not an ELF binary")
	}
	class := header[4]
	osabi := header[7]
	if osabi != 0 && osabi != 3 {
		return upgradeError(http.StatusPreconditionFailed, errUpgradePlatform,
			"uploaded binary targets an unsupported operating system")
	}
	machine := elfMachine(header)
	platform, known := elfPlatforms[runtime.GOARCH]
	if known {
		if class != platform.class || machine != platform.machine {
			return upgradeError(http.StatusPreconditionFailed, errUpgradePlatform,
				"uploaded binary does not match this agent platform")
		}
	}
	return nil
}

func elfMachine(header []byte) uint16 {
	switch header[5] {
	case 2: // ELFDATA2MSB
		return binary.BigEndian.Uint16(header[18:20])
	default:
		return binary.LittleEndian.Uint16(header[18:20])
	}
}

func stagedBinaryVersion(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, path, "--version")
	// The agent version can be overridden through NGINX_UI_AGENT_VERSION; the
	// staged binary must be judged by its stamped version, not this process's
	// environment.
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	output, err := command.Output()
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(output))
	if len(fields) != 2 || fields[0] != upgradeVersionOutputPrefix {
		return "", fmt.Errorf("unexpected version output %q", strings.TrimSpace(string(output)))
	}
	return fields[1], nil
}

func verifyStagedBinary(path, version string) *upgradeHTTPError {
	if herr := checkStagedELF(path); herr != nil {
		return herr
	}
	actual, err := stagedBinaryVersion(path)
	if err != nil {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded binary failed the version check: {0}", err.Error())
	}
	if actual != version {
		return upgradeError(http.StatusUnsupportedMediaType, errUpgradeBadBinary,
			"uploaded binary reports version {0}, expected {1}", actual, version)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Filesystem helpers
// ---------------------------------------------------------------------------

func (c *agentConfig) upgradeDeadline() time.Duration {
	seconds := c.AgentUpgradeDeadlineSeconds
	if seconds == 0 {
		seconds = defaultUpgradeDeadlineSeconds
	}
	if seconds < minUpgradeDeadlineSeconds {
		seconds = minUpgradeDeadlineSeconds
	}
	if seconds > maxUpgradeDeadlineSeconds {
		seconds = maxUpgradeDeadlineSeconds
	}
	return time.Duration(seconds) * time.Second
}

func fileSHA256(path string) (string, int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	hasher := sha256.New()
	size, err := io.Copy(hasher, file)
	if err != nil {
		return "", size, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), size, nil
}

func copyFile(source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()

	output, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		_ = os.Remove(destination)
		return err
	}
	if err := output.Chmod(mode); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}

func syncDir(dir string) {
	handle, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = handle.Sync()
	_ = handle.Close()
}

func diskFreeBytes(path string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

func firstUpgradeError(errs ...error) string {
	for _, err := range errs {
		if err != nil {
			return err.Error()
		}
	}
	return ""
}
