package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// nginx log levels, aligned with internal/nginx so the controller reads the
// same numbers.
const (
	levelUnknown = -1
	levelDebug   = 0
	levelInfo    = 1
	levelNotice  = 2
	levelWarn    = 3
	levelError   = 4
	levelCrit    = 5
	levelAlert   = 6
	levelEmerg   = 7
)

var logLevels = [...]string{"debug", "info", "notice", "warn", "error", "crit", "alert", "emerg"}

func logLevelOf(output string) int {
	level := levelUnknown
	for index, name := range logLevels {
		if strings.Contains(output, "["+name+"]") {
			level = index
		}
	}
	return level
}

type controlOperation struct {
	ID         string     `json:"id"`
	Action     string     `json:"action"`
	State      string     `json:"state"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Message    string     `json:"message,omitempty"`
	Level      int        `json:"level"`
	ExitCode   *int       `json:"exit_code,omitempty"`
}

type nginxController struct {
	cfg *agentConfig

	mu        sync.Mutex
	lastOut   string
	lastLevel int

	buildOnce  sync.Once
	buildCache map[string]string

	controlMu  sync.Mutex
	control    *controlOperation
	lastReload time.Time
	reloadBusy bool

	// testFn and reloadFn let unit tests replace command execution. Production
	// builds leave them nil and use the real nginx commands.
	testFn   func() (string, error)
	reloadFn func() (string, error)
}

func newNginxController(cfg *agentConfig) *nginxController {
	return &nginxController{cfg: cfg, lastLevel: levelUnknown}
}

func (n *nginxController) sbin() string {
	if n.cfg.NginxSbinPath != "" {
		return n.cfg.NginxSbinPath
	}
	if path, err := exec.LookPath("nginx"); err == nil {
		return path
	}
	return windowsNginxBinaryFallback(n.cfg)
}

func (n *nginxController) exeDir() string {
	sbin := n.sbin()
	if sbin == "" {
		return ""
	}
	if dir := filepath.Dir(sbin); dir != "" && dir != "." {
		return dir
	}
	return ""
}

// prefix is the nginx prefix relative configure paths resolve against: the
// configure-time --prefix when nginx reports one, otherwise the directory of
// the nginx executable (or the prefix hinted by [nginx] ConfigDir).
func (n *nginxController) prefix() string {
	return nginxPrefixFor(runtime.GOOS, n.buildArgs()["prefix"], n.exeDir(),
		configuredNginxPrefix(n.cfg.NginxConfigDir))
}

// cmdDir is the working directory for nginx commands: the executable directory
// on Unix and the nginx prefix on Windows, where relative paths are resolved
// against the prefix.
func (n *nginxController) cmdDir() string {
	if runtime.GOOS == "windows" {
		if prefix := n.prefix(); prefix != "" && prefix != "." {
			return prefix
		}
		return ""
	}
	return n.exeDir()
}

// buildArgs parses the configure arguments of nginx -V once.
func (n *nginxController) buildArgs() map[string]string {
	n.buildOnce.Do(func() {
		args := map[string]string{}
		sbin := n.sbin()
		if sbin == "" {
			n.buildCache = args
			return
		}
		cmd := exec.Command(sbin, "-V")
		if dir := n.exeDir(); dir != "" {
			cmd.Dir = dir
		}
		output, _ := cmd.CombinedOutput()
		args = parseNginxConfigureArguments(string(output))
		n.buildCache = args
	})
	return n.buildCache
}

func (n *nginxController) confDir() string {
	if n.cfg.NginxConfigDir != "" {
		return n.cfg.NginxConfigDir
	}
	return nginxConfDirFor(runtime.GOOS, n.buildArgs()["conf-path"], n.prefix())
}

func (n *nginxController) confEntryFile() string {
	return nginxConfEntryFor(runtime.GOOS, n.buildArgs()["conf-path"], n.prefix(), n.confDir())
}

func (n *nginxController) pidPath() string {
	if n.cfg.NginxPIDPath != "" {
		return n.cfg.NginxPIDPath
	}
	return nginxPIDPathFor(runtime.GOOS, n.buildArgs()["pid-path"], n.prefix(), func(candidate string) bool {
		_, err := os.Stat(candidate)
		return err == nil
	})
}

func (n *nginxController) accessLogPath() string {
	if n.cfg.NginxAccessLogPath != "" {
		return n.cfg.NginxAccessLogPath
	}
	path := n.buildArgs()["http-log-path"]
	if path == "" {
		return ""
	}
	return resolveNginxPath(n.prefix(), path)
}

func (n *nginxController) errorLogPath() string {
	if n.cfg.NginxErrorLogPath != "" {
		return n.cfg.NginxErrorLogPath
	}
	path := n.buildArgs()["error-log-path"]
	if path == "" {
		return ""
	}
	return resolveNginxPath(n.prefix(), path)
}

// modulesPath returns the nginx modules directory when it exists on this node,
// and an empty string otherwise. A restore keeps absolute symlink targets
// inside it, mirroring the full binary's GetModulesPath: modules are loaded by
// their built prefix path, not by a path under the configuration directory.
func (n *nginxController) modulesPath() string {
	for _, candidate := range nginxModulesPathCandidates(runtime.GOOS, n.buildArgs()["modules-path"], n.prefix()) {
		if !filepath.IsAbs(candidate) {
			continue
		}
		cleaned := filepath.Clean(candidate)
		if info, err := os.Stat(cleaned); err == nil && info.IsDir() {
			return cleaned
		}
	}
	return ""
}

// run executes a command the way the full binary does: combined output on
// success, and the process error on failure.
func (n *nginxController) run(command string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nginxCommandTimeout)
	defer cancel()

	var cmd *exec.Cmd
	if len(args) == 0 {
		cmd = shellCommandContext(ctx, command)
	} else {
		cmd = exec.CommandContext(ctx, command, args...)
		if dir := n.cmdDir(); dir != "" {
			cmd.Dir = dir
		}
	}
	out, err := cmd.CombinedOutput()
	n.remember(string(out))
	return string(out), err
}

func (n *nginxController) remember(output string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lastOut = output
	n.lastLevel = logLevelOf(output)
}

func (n *nginxController) snapshot() (string, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lastOut, n.lastLevel
}

func (n *nginxController) test() (string, error) {
	if n.testFn != nil {
		return n.testFn()
	}
	if n.cfg.NginxTestConfigCmd != "" {
		return n.run(n.cfg.NginxTestConfigCmd)
	}
	sbin := n.sbin()
	if sbin == "" {
		return n.run("nginx", "-t")
	}
	return n.run(sbin, "-t")
}

func (n *nginxController) reload() (string, error) {
	if n.reloadFn != nil {
		return n.reloadFn()
	}
	if !n.isRunning() {
		return n.restartNow()
	}
	if n.cfg.NginxReloadCmd != "" {
		return n.run(n.cfg.NginxReloadCmd)
	}
	sbin := n.sbin()
	if sbin == "" {
		return n.run("nginx", "-s", "reload")
	}
	return n.run(sbin, "-s", "reload")
}

func (n *nginxController) restartNow() (string, error) {
	if n.cfg.NginxRestartCmd != "" {
		return n.run(n.cfg.NginxRestartCmd)
	}
	sbin := n.sbin()
	if sbin == "" {
		sbin = "nginx"
	}
	if n.isRunning() {
		if useStartStopDaemon {
			if _, err := exec.LookPath("start-stop-daemon"); err == nil {
				pid := n.pidPath()
				if out, err := n.run("start-stop-daemon", "--stop", "--quiet", "--oknodo",
					"--retry=TERM/30/KILL/5", "--pidfile", pid); err != nil {
					return out, err
				}
				return n.run("start-stop-daemon", "--start", "--quiet", "--pidfile", pid, "--exec", sbin)
			}
		}
		out, err := n.run(sbin, "-s", "quit")
		if err != nil && useStartStopDaemon {
			return out, err
		}
		stopped := false
		for i := 0; i < 100; i++ {
			if !n.isRunning() {
				stopped = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !stopped && !useStartStopDaemon {
			terminateNginxProcess(n.pid())
			for i := 0; i < 100; i++ {
				if !n.isRunning() {
					stopped = true
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if !stopped {
				if err != nil {
					return out, err
				}
				return out, errors.New("nginx did not stop after quit and termination")
			}
		}
	}
	return startNginxProcess(n, sbin)
}

func (n *nginxController) isRunning() bool {
	if pidPath := n.pidPath(); pidPath != "" {
		if raw, err := os.ReadFile(pidPath); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 && processAlive(pid) {
				return true
			}
		}
	}
	return len(findProcessIDs(nginxProcessName)) > 0
}

// pid returns the nginx master PID from the configured pid file, or 0 when the
// file is missing, malformed or the process is gone.
func (n *nginxController) pid() int {
	pidPath := n.pidPath()
	if pidPath == "" {
		return 0
	}
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0
	}
	if !processAlive(pid) {
		return 0
	}
	return pid
}

// controlFailed mirrors ControlResult.IsError of the full binary.
func controlFailed(output string, err error) bool {
	return logLevelOf(output) > levelWarn || err != nil
}

func controlMessage(output string, err error) string {
	if err == nil {
		return output
	}
	return strings.TrimSpace(strings.Join([]string{output, err.Error()}, " "))
}

func detectErrorCategory(message string, err error) string {
	if err == nil {
		return ""
	}
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "failed (2: no such file or directory)") ||
		(strings.Contains(lower, "open()") && strings.Contains(lower, "no such file or directory")):
		return "missing_include"
	case strings.Contains(lower, "unknown directive") ||
		strings.Contains(lower, "invalid number of arguments") ||
		strings.Contains(lower, "directive is not terminated by") ||
		strings.Contains(lower, "unexpected end of file"):
		return "syntax_error"
	default:
		return "nginx_runtime_error"
	}
}

func writeNginxError(w http.ResponseWriter, message string) {
	writeJSON(w, http.StatusInternalServerError, map[string]any{
		"scope":   "nginx",
		"code":    50000,
		"message": "nginx error: {0}",
		"params":  []string{message},
	})
}

func (n *nginxController) currentControl() *controlOperation {
	n.controlMu.Lock()
	defer n.controlMu.Unlock()
	if n.control == nil {
		return nil
	}
	operation := *n.control
	return &operation
}

func (s *server) handleNginxStatus(w http.ResponseWriter, r *http.Request) {
	output, level := s.nginx.snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"running": s.nginx.isRunning(),
		"pid":     s.nginx.pid(),
		"message": output,
		"level":   level,
		"control": s.nginx.currentControl(),
	})
}

func (s *server) handleNginxTest(w http.ResponseWriter, r *http.Request) {
	output, err := s.nginx.test()
	message := controlMessage(output, err)
	level := logLevelOf(message)
	if level == levelUnknown && err != nil {
		level = levelError
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"message":        message,
		"level":          level,
		"test_scope":     "global",
		"error_category": detectErrorCategory(message, err),
	})
}

func (s *server) handleNginxReload(w http.ResponseWriter, r *http.Request) {
	s.nginx.controlMu.Lock()
	if s.nginx.reloadBusy {
		s.nginx.controlMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{"message": "another Nginx reload is already running"})
		return
	}
	if !s.nginx.lastReload.IsZero() {
		if retryAfter := 2*time.Second - time.Since(s.nginx.lastReload); retryAfter > 0 {
			s.nginx.controlMu.Unlock()
			seconds := int(math.Ceil(retryAfter.Seconds()))
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"message":     "Nginx reload is cooling down",
				"retry_after": seconds,
			})
			return
		}
	}
	s.nginx.reloadBusy = true
	s.nginx.controlMu.Unlock()

	defer func() {
		s.nginx.controlMu.Lock()
		s.nginx.reloadBusy = false
		s.nginx.lastReload = time.Now()
		s.nginx.controlMu.Unlock()
	}()

	testOutput, testErr := s.nginx.test()
	if controlFailed(testOutput, testErr) {
		writeNginxError(w, controlMessage(testOutput, testErr))
		return
	}
	output, err := s.nginx.reload()
	if controlFailed(output, err) {
		writeNginxError(w, controlMessage(output, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"message": output,
		"level":   logLevelOf(output),
	})
}

func (s *server) handleNginxRestart(w http.ResponseWriter, r *http.Request) {
	var request struct {
		OperationID string `json:"operation_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil && !errors.Is(err, os.ErrClosed) {
		if err.Error() != "EOF" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "invalid restart request"})
			return
		}
	}
	if request.OperationID != "" && !isUUID(request.OperationID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"message": "operation_id must be a valid UUID"})
		return
	}

	s.nginx.controlMu.Lock()
	if s.nginx.control != nil && s.nginx.control.State == "running" {
		operation := *s.nginx.control
		s.nginx.controlMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"message": "another Nginx control operation is already running",
			"control": operation,
		})
		return
	}
	id := request.OperationID
	if id == "" {
		generated, err := newUUID()
		if err != nil {
			s.nginx.controlMu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"message": err.Error()})
			return
		}
		id = generated
	}
	operation := &controlOperation{
		ID:        id,
		Action:    "restart",
		State:     "running",
		StartedAt: time.Now(),
		Level:     levelUnknown,
	}
	s.nginx.control = operation
	s.nginx.controlMu.Unlock()

	go func() {
		time.Sleep(500 * time.Millisecond)
		output, err := s.nginx.restartNow()

		s.nginx.controlMu.Lock()
		defer s.nginx.controlMu.Unlock()
		finished := time.Now()
		operation.FinishedAt = &finished
		operation.Message = controlMessage(output, err)
		operation.Level = logLevelOf(output)
		if err != nil {
			operation.State = "failed"
			code := 1
			operation.ExitCode = &code
			return
		}
		operation.State = "succeeded"
		code := 0
		operation.ExitCode = &code
	}()

	writeJSON(w, http.StatusOK, map[string]any{
		"message": "ok",
		"control": operation,
	})
}
