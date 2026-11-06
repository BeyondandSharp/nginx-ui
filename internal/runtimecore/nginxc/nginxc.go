// Package nginxc is a dependency-light controller for a locally installed
// nginx binary.
//
// It is the local-mode subset of internal/nginx reimplemented around an
// injected Config: nothing in this package reads global settings, a database,
// or a controller. It deliberately imports only the standard library,
// pathutil, and gopsutil so the minimal agent can use it without pulling in
// the web application's dependency graph.
//
// The Controller is safe for concurrent use after New. Path discovery is
// performed lazily on first use and cached for the lifetime of the
// Controller.
package nginxc

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultCommandTimeout bounds one nginx invocation when Config does not
	// provide a timeout.
	DefaultCommandTimeout = 30 * time.Second

	// stopWaitTimeout is how long a restart waits for the stopped nginx
	// process to disappear before reporting a failure.
	stopWaitTimeout = 10 * time.Second
	// stopPollInterval is the delay between process checks while waiting for
	// nginx to stop.
	stopPollInterval = 100 * time.Millisecond
	// maxOperations bounds the number of restart operation snapshots kept
	// for late lookups.
	maxOperations = 32
)

const (
	// LevelSuccess is the Result.Level of a command that exited with code 0.
	LevelSuccess = "success"
	// LevelError is the Result.Level of a command that exited non-zero.
	LevelError = "error"
)

// Config describes the nginx installation to control. Every path is optional;
// an empty value is discovered from `nginx -V` or replaced by the documented
// fallback. The zero value is valid and controls an nginx binary found in
// PATH with the conventional Debian layout.
type Config struct {
	// SbinPath is the nginx executable. When empty, exec.LookPath("nginx")
	// is used and the bare name "nginx" remains the final fallback.
	SbinPath string
	// ConfigDir is the nginx configuration directory. When empty it is
	// derived from `nginx -V --conf-path` (or --prefix), then /etc/nginx.
	ConfigDir string
	// ConfigPath is the main nginx.conf. When empty it is taken from
	// `nginx -V --conf-path`, then <ConfigDir>/nginx.conf.
	ConfigPath string
	// PIDPath is the nginx master PID file. When empty it is taken from
	// `nginx -V --pid-path`, then /etc/nginx/nginx.pid.
	PIDPath string
	// AccessLogPath is the access log file. When empty it is taken from
	// `nginx -V --http-log-path`, then /var/log/nginx/access.log.
	AccessLogPath string
	// ErrorLogPath is the error log file. When empty it is taken from
	// `nginx -V --error-log-path`, then /var/log/nginx/error.log.
	ErrorLogPath string
	// CommandTimeout bounds each nginx invocation. Defaults to 30s.
	CommandTimeout time.Duration

	// Optional directory layout. Empty values are derived from ConfigDir.
	SitesAvailableDir   string
	SitesEnabledDir     string
	StreamsAvailableDir string
	StreamsEnabledDir   string
	MaintenanceDir      string
	CertDirs            []string
	LogDirs             []string

	// RestartStrategy selects how nginx is stopped and started:
	// "auto" (default), "start-stop-daemon", or "signal".
	RestartStrategy string
}

// Restart strategies accepted by Config.RestartStrategy.
const (
	RestartStrategyAuto            = "auto"
	RestartStrategyStartStopDaemon = "start-stop-daemon"
	RestartStrategySignal          = "signal"
)

// Info is the resolved local nginx installation.
type Info struct {
	SbinPath      string
	ConfigDir     string
	ConfigPath    string
	PIDPath       string
	AccessLogPath string
	ErrorLogPath  string
	// Version is the nginx version token from `nginx -V`, or the first line
	// of its output when no token can be parsed.
	Version string
	// Modules lists the modules named by `--with-*`, `--add-module` and
	// `--add-dynamic-module` configure arguments, in output order and without
	// duplicates.
	Modules []string
}

// Result is the outcome of a command that ran to completion.
//
// Level is "success" when ExitCode is zero and "error" otherwise. A non-zero
// ExitCode is a normal nginx result, not a Go error: callers that want to
// report the nginx status must inspect OK.
type Result struct {
	OK       bool
	Output   string
	ExitCode int
	Level    string
}

// Layout is the filesystem layout nginx and the agent operate on.
type Layout struct {
	ConfigDir           string
	SitesAvailableDir   string
	SitesEnabledDir     string
	StreamsAvailableDir string
	StreamsEnabledDir   string
	MaintenanceDir      string
	CertDirs            []string
	LogDirs             []string
}

// Controller controls one local nginx installation. Create it with New and
// reuse it: discovery and the operation history live on the Controller.
type Controller struct {
	cfg     Config
	timeout time.Duration

	// sbin is the executable used for every nginx invocation. It is either
	// Config.SbinPath or the result of exec.LookPath("nginx"); it falls back
	// to the bare name so the eventual command reports a useful not-found
	// error.
	sbin string
	// commandDir is the working directory for child processes, set only when
	// sbin names a path rather than a bare command.
	commandDir string

	// discoveryMu guards the lazily discovered paths and version output.
	discoveryMu   sync.Mutex
	discovered    bool
	info          Info
	versionLoaded bool
	versionOutput string

	// operationMu guards the bounded restart operation history.
	operationMu sync.Mutex
	operations  map[string]*Operation
	operationID []string
	runningID   string
}

// New builds a Controller for cfg. It performs only the cheap executable
// lookup; `nginx -V` discovery runs lazily on first use (Info, Reload,
// IsRunning, Restart, Layout).
func New(cfg Config) *Controller {
	timeout := cfg.CommandTimeout
	if timeout <= 0 {
		timeout = DefaultCommandTimeout
	}

	sbin := strings.TrimSpace(cfg.SbinPath)
	if sbin == "" {
		if path, err := exec.LookPath("nginx"); err == nil {
			sbin = path
		} else {
			sbin = "nginx"
		}
	}

	c := &Controller{
		cfg:        cfg,
		timeout:    timeout,
		sbin:       sbin,
		operations: make(map[string]*Operation),
	}
	if isPath(sbin) {
		c.commandDir = filepath.Dir(sbin)
	}
	return c
}

// Info resolves and returns the local nginx installation. Path discovery and
// the `nginx -V` output are cached.
//
// The error result is reserved for future use: a missing binary still yields
// the documented fallback paths, with an empty Version and Modules. The
// returned slices are owned by the caller.
func (c *Controller) Info(ctx context.Context) (Info, error) {
	ctx = nonNilContext(ctx)
	info := c.discover(ctx)
	versionOutput := c.version(ctx)
	info.Version = parseVersion(versionOutput)
	info.Modules = parseModules(versionOutput)
	return info, nil
}

// Layout returns the filesystem layout for this nginx. Explicit Config fields
// win; everything else is derived from the resolved ConfigDir. The returned
// slices are copies.
func (c *Controller) Layout() Layout {
	info := c.discover(context.Background())
	return Layout{
		ConfigDir:           info.ConfigDir,
		SitesAvailableDir:   c.dirOrJoin(c.cfg.SitesAvailableDir, "sites-available", info.ConfigDir),
		SitesEnabledDir:     c.dirOrJoin(c.cfg.SitesEnabledDir, "sites-enabled", info.ConfigDir),
		StreamsAvailableDir: c.dirOrJoin(c.cfg.StreamsAvailableDir, "streams-available", info.ConfigDir),
		StreamsEnabledDir:   c.dirOrJoin(c.cfg.StreamsEnabledDir, "streams-enabled", info.ConfigDir),
		MaintenanceDir:      c.dirOrJoin(c.cfg.MaintenanceDir, "maintenance", info.ConfigDir),
		CertDirs:            c.dirsOrDefault(c.cfg.CertDirs, filepath.Join(info.ConfigDir, "certs")),
		LogDirs:             c.dirsOrDefault(c.cfg.LogDirs, filepath.Join(info.ConfigDir, "logs")),
	}
}

// dirOrJoin returns configured when set, otherwise the named subdirectory of
// configDir.
func (c *Controller) dirOrJoin(configured, name, configDir string) string {
	if configured != "" {
		return configured
	}
	return filepath.Join(configDir, name)
}

// dirsOrDefault returns a copy of configured when non-empty, otherwise the
// single default directory.
func (c *Controller) dirsOrDefault(configured []string, defaultDir string) []string {
	if len(configured) > 0 {
		out := make([]string, len(configured))
		copy(out, configured)
		return out
	}
	return []string{defaultDir}
}

// Test runs `nginx -t` and reports the configuration check result.
//
// A failing nginx test is not a Go error: it returns Result{OK:false,
// Level:"error"} with a nil error, so the caller can decide how to surface it.
// The error result is non-nil only when the command could not be executed
// (context cancellation or timeout, missing binary, or another start failure).
func (c *Controller) Test(ctx context.Context) (Result, error) {
	ctx = nonNilContext(ctx)
	output, exitCode, err := c.run(ctx, c.sbin, "-t")
	if err != nil {
		return Result{}, err
	}
	return resultOf(output, exitCode), nil
}

// Reload reloads the running nginx with `nginx -s reload`. When nginx is not
// running it synchronously starts the sbin instead, mirroring the restart
// fallback of the existing controller.
//
// Like Test, a non-zero nginx exit code is reported through Result with a nil
// error; err is non-nil only for execution failures.
func (c *Controller) Reload(ctx context.Context) (Result, error) {
	ctx = nonNilContext(ctx)
	info := c.discover(ctx)

	running, _, err := c.checkPIDFile(info.PIDPath)
	if err != nil {
		return Result{}, err
	}

	var output string
	var exitCode int
	if running {
		output, exitCode, err = c.run(ctx, c.sbin, "-s", "reload")
	} else {
		output, exitCode, err = c.start(ctx)
	}
	if err != nil {
		return Result{}, err
	}
	return resultOf(output, exitCode), nil
}

// IsRunning reports whether nginx is running according to its PID file.
//
// A missing, empty, malformed, or stale PID file yields (false, 0, nil); only
// an unexpected read or process-inspection failure yields an error.
func (c *Controller) IsRunning(ctx context.Context) (running bool, pid int, err error) {
	ctx = nonNilContext(ctx)
	info := c.discover(ctx)
	return c.checkPIDFile(info.PIDPath)
}

// resultOf converts a completed command into a Result.
func resultOf(output string, exitCode int) Result {
	ok := exitCode == 0
	level := LevelError
	if ok {
		level = LevelSuccess
	}
	return Result{OK: ok, Output: output, ExitCode: exitCode, Level: level}
}

// nonNilContext makes a nil context usable without panicking.
func nonNilContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// isPath reports whether sbin names a path rather than a bare command name.
func isPath(sbin string) bool {
	return filepath.IsAbs(sbin) ||
		strings.ContainsRune(sbin, '/') ||
		strings.ContainsRune(sbin, '\\')
}

// ErrOperationRunning is returned when Restart is called while another restart
// operation is still running.
var ErrOperationRunning = errors.New("another nginx restart operation is already running")
