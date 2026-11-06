package nginxc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// run executes one command bounded by the configured timeout and returns its
// combined output and exit code. A non-zero exit status is not an error: it is
// reported through the exit code so callers can map it to a Result or an
// operation state. The error result is non-nil only when the process could not
// be executed or the context expired.
func (c *Controller) run(ctx context.Context, name string, args ...string) (string, int, error) {
	ctx = nonNilContext(ctx)
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	if c.commandDir != "" {
		cmd.Dir = c.commandDir
	}

	output, err := cmd.CombinedOutput()
	text := string(output)
	if err == nil {
		return text, 0, nil
	}

	// A command killed by the timeout is an execution failure, not an nginx
	// exit status. Check the context before inspecting the process error.
	if ctx.Err() != nil {
		return text, -1, ctx.Err()
	}

	var exitError *exec.ExitError
	if errors.As(err, &exitError) {
		return text, exitError.ExitCode(), nil
	}
	return text, -1, err
}

// start runs the sbin directly, passing -c only when ConfigPath was explicitly
// configured. It is the start half shared by Reload's fallback and restarts
// that did not stop nginx through start-stop-daemon.
func (c *Controller) start(ctx context.Context) (string, int, error) {
	return c.run(ctx, c.sbin, c.startArgs()...)
}

// startArgs returns the arguments for a direct sbin start. The discovered
// ConfigPath is intentionally not passed: only an explicit Config.ConfigPath
// overrides the nginx compile-time default.
func (c *Controller) startArgs() []string {
	if c.cfg.ConfigPath == "" {
		return nil
	}
	return []string{"-c", c.cfg.ConfigPath}
}

// checkPIDFile inspects one PID file. Missing, empty, malformed, and stale
// files are all reported as not running with a nil error.
func (c *Controller) checkPIDFile(pidPath string) (bool, int, error) {
	if pidPath == "" {
		return false, 0, nil
	}

	data, err := os.ReadFile(pidPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, 0, nil
		}
		return false, 0, err
	}

	pid, ok := parsePID(data)
	if !ok {
		return false, 0, nil
	}

	exists, err := process.PidExists(int32(pid))
	if err != nil {
		return false, 0, err
	}
	if !exists {
		return false, 0, nil
	}
	return true, pid, nil
}

// parsePID parses a PID file value and rejects values outside the int32 range
// gopsutil accepts.
func parsePID(data []byte) (int, bool) {
	value := strings.TrimSpace(string(data))
	if value == "" {
		return 0, false
	}
	parsed, err := strconv.ParseInt(value, 10, 32)
	if err != nil || parsed <= 0 || parsed > math.MaxInt32 {
		return 0, false
	}
	return int(parsed), true
}

// usesStartStopDaemon reports whether the configured restart strategy selects
// start-stop-daemon. "auto" selects it only on Linux when it is in PATH.
func (c *Controller) usesStartStopDaemon() bool {
	switch c.cfg.RestartStrategy {
	case RestartStrategyStartStopDaemon:
		return true
	case RestartStrategySignal:
		return false
	default:
		if runtime.GOOS != "linux" {
			return false
		}
		_, err := exec.LookPath("start-stop-daemon")
		return err == nil
	}
}

// restart performs one synchronous stop/start sequence and returns its
// combined output and the exit code of the last command that ran. A non-zero
// exit code is accompanied by an error because the sequence could not finish.
func (c *Controller) restart(ctx context.Context) (string, int, error) {
	info := c.discover(ctx)

	running, _, err := c.checkPIDFile(info.PIDPath)
	if err != nil {
		return "", -1, fmt.Errorf("check nginx status: %w", err)
	}

	parts := make([]string, 0, 2)
	lastExitCode := -1

	// The start-stop-daemon start is only used when start-stop-daemon also
	// performed the stop. A restart that finds nginx stopped, or a signal
	// stop, starts the sbin directly.
	stoppedWithDaemon := false
	if running {
		if info.PIDPath != "" && c.usesStartStopDaemon() {
			output, exitCode, runErr := c.run(ctx, "start-stop-daemon",
				"--stop", "--quiet", "--oknodo", "--retry=TERM/30/KILL/5",
				"--pidfile", info.PIDPath)
			parts = appendOutput(parts, output)
			lastExitCode = exitCode
			if runErr != nil {
				return strings.Join(parts, "\n"), exitCode, fmt.Errorf("stop nginx: %w", runErr)
			}
			if exitCode != 0 {
				return strings.Join(parts, "\n"), exitCode, fmt.Errorf("stop nginx: exit code %d", exitCode)
			}
			stoppedWithDaemon = true
		} else {
			output, exitCode, runErr := c.run(ctx, c.sbin, "-s", "stop")
			parts = appendOutput(parts, output)
			lastExitCode = exitCode
			if runErr != nil {
				return strings.Join(parts, "\n"), exitCode, fmt.Errorf("stop nginx: %w", runErr)
			}
			if exitCode != 0 {
				return strings.Join(parts, "\n"), exitCode, fmt.Errorf("stop nginx: exit code %d", exitCode)
			}
		}

		if err := c.waitStopped(ctx, info.PIDPath); err != nil {
			return strings.Join(parts, "\n"), lastExitCode, err
		}
	}

	var (
		output   string
		exitCode int
		runErr   error
	)
	if stoppedWithDaemon {
		output, exitCode, runErr = c.run(ctx, "start-stop-daemon",
			"--start", "--quiet", "--pidfile", info.PIDPath, "--exec", c.sbin)
	} else {
		output, exitCode, runErr = c.start(ctx)
	}
	parts = appendOutput(parts, output)
	lastExitCode = exitCode
	if runErr != nil {
		return strings.Join(parts, "\n"), exitCode, fmt.Errorf("start nginx: %w", runErr)
	}
	if exitCode != 0 {
		return strings.Join(parts, "\n"), exitCode, fmt.Errorf("start nginx: exit code %d", exitCode)
	}

	return strings.Join(parts, "\n"), 0, nil
}

// waitStopped polls the PID file until its process is gone. It waits at most
// stopWaitTimeout and honors context cancellation.
func (c *Controller) waitStopped(ctx context.Context, pidPath string) error {
	deadline := time.Now().Add(stopWaitTimeout)
	for {
		running, _, err := c.checkPIDFile(pidPath)
		if err != nil {
			return fmt.Errorf("check nginx status while waiting for stop: %w", err)
		}
		if !running {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("nginx did not stop within %s", stopWaitTimeout)
		}

		timer := time.NewTimer(stopPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// appendOutput appends a non-empty, trimmed command output.
func appendOutput(parts []string, output string) []string {
	if trimmed := strings.TrimSpace(output); trimmed != "" {
		parts = append(parts, trimmed)
	}
	return parts
}
