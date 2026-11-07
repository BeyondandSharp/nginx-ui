// Package moduleio is the seam through which core packages use the local files
// module. The plugin host installs the runners at startup, so a package that
// moves into a module (for example nginx management) can delegate reads and
// transactional writes without importing the API layer and creating a cycle.
package moduleio

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// ErrUnavailable reports that no local files runner has been installed. A
// caller treats it like any other module failure and falls back to direct I/O.
var ErrUnavailable = errors.New("local files module is not available")

// FilesRunner executes one files action such as files.read.
type FilesRunner func(ctx context.Context, action string, params map[string]any) ([]byte, error)

// ApplyRunner executes one transactional apply request.
type ApplyRunner func(ctx context.Context, request agentapi.ApplyRequest) ([]byte, error)

// TerminalEnsure installs the local terminal module when it is bundled.
type TerminalEnsure func(ctx context.Context) error

// TerminalRun runs the local terminal module as a duplex process.
type TerminalRun func(ctx context.Context, stdin io.Reader, stdout io.Writer) error

var (
	mu             sync.RWMutex
	files          FilesRunner
	apply          ApplyRunner
	terminalEnsure TerminalEnsure
	terminalRun    TerminalRun
)

// SetRunners installs the local module runners. The plugin host calls it once
// at startup.
func SetRunners(filesRunner FilesRunner, applyRunner ApplyRunner) {
	mu.Lock()
	files = filesRunner
	apply = applyRunner
	mu.Unlock()
}

// SetTerminalRunners installs the local terminal module runners. The plugin
// host calls it once at startup.
func SetTerminalRunners(ensure TerminalEnsure, run TerminalRun) {
	mu.Lock()
	terminalEnsure = ensure
	terminalRun = run
	mu.Unlock()
}

// EnsureTerminal installs the local terminal module when it is available.
func EnsureTerminal(ctx context.Context) error {
	mu.RLock()
	ensure := terminalEnsure
	mu.RUnlock()
	if ensure == nil {
		return ErrUnavailable
	}
	return ensure(ctx)
}

// RunTerminal runs the local terminal module as a duplex process.
func RunTerminal(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
	mu.RLock()
	run := terminalRun
	mu.RUnlock()
	if run == nil {
		return ErrUnavailable
	}
	return run(ctx, stdin, stdout)
}

// ReadFile asks the files module to read an allowlisted path.
func ReadFile(ctx context.Context, action string, params map[string]any) ([]byte, error) {
	mu.RLock()
	runner := files
	mu.RUnlock()
	if runner == nil {
		return nil, ErrUnavailable
	}
	return runner(ctx, action, params)
}

// Apply asks the files module to execute a transactional apply request.
func Apply(ctx context.Context, request agentapi.ApplyRequest) ([]byte, error) {
	mu.RLock()
	runner := apply
	mu.RUnlock()
	if runner == nil {
		return nil, ErrUnavailable
	}
	return runner(ctx, request)
}
