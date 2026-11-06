// Package runtimecore is the embedded runtime half of the minimal agent. It
// owns local nginx control, allowlisted file transactions, bounded log access,
// host metrics, and a small apply journal. It has no database, web framework, or
// controller dependency.
package runtimecore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/fsx"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/logs"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/metrics"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/nginxc"
)

const (
	maxReadBytes      = 2 << 20
	maxJournalEntries = 100
	journalFileName   = "journal.json"
)

// Config configures the runtime core.
type Config struct {
	Nginx          nginxc.Config
	DataDir        string
	LogDirs        []string
	CertDirs       []string
	MaintenanceDir string
	RuntimeVersion string
	Logger         *slog.Logger
	JournalEntries int
}

// Core implements the runtime surface the agent exposes.
type Core struct {
	cfg     Config
	nginx   *nginxc.Controller
	logger  *slog.Logger
	dataDir string

	applyMu sync.Mutex

	discoveryOnce sync.Once
	roots         fsx.Roots
	logDirs       []string
	certDirs      []string
	logReader     *logs.Reader

	metrics *metrics.Collector

	journalMu   sync.Mutex
	journal     []agentapi.ApplyRecord
	journalPath string
	journalMax  int
}

// New creates the runtime core and loads its journal. Discovery of the nginx
// installation stays lazy so a missing binary does not prevent the agent from
// starting and reporting diagnostics.
func New(cfg Config) (*Core, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("runtimecore: data directory is required")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("runtimecore: create data directory: %w", err)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	limit := cfg.JournalEntries
	if limit <= 0 {
		limit = maxJournalEntries
	}
	core := &Core{
		cfg:         cfg,
		nginx:       nginxc.New(cfg.Nginx),
		logger:      logger,
		dataDir:     cfg.DataDir,
		metrics:     metrics.New(0),
		journalPath: filepath.Join(cfg.DataDir, journalFileName),
		journalMax:  limit,
	}
	core.loadJournal()
	return core, nil
}

// Info reports the local nginx installation and the directory layout the
// controller uses to build apply operations.
func (c *Core) Info(ctx context.Context) (agentapi.Info, error) {
	info, _ := c.nginx.Info(nonNil(ctx))
	layout := c.nginx.Layout()
	dirs, logDirs, certDirs := c.ensureLayout(layout)
	_ = dirs
	return agentapi.Info{
		RuntimeVersion: c.cfg.RuntimeVersion,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		Capabilities:   agentapi.AllCapabilities(),
		Nginx: agentapi.NginxInfo{
			SbinPath:      info.SbinPath,
			ConfigDir:     info.ConfigDir,
			ConfigPath:    info.ConfigPath,
			PIDPath:       info.PIDPath,
			AccessLogPath: info.AccessLogPath,
			ErrorLogPath:  info.ErrorLogPath,
			Version:       info.Version,
			Modules:       info.Modules,
		},
		Layout: agentapi.Layout{
			ConfigDir:           layout.ConfigDir,
			SitesAvailableDir:   layout.SitesAvailableDir,
			SitesEnabledDir:     layout.SitesEnabledDir,
			StreamsAvailableDir: layout.StreamsAvailableDir,
			StreamsEnabledDir:   layout.StreamsEnabledDir,
			MaintenanceDir:      layout.MaintenanceDir,
			CertDirs:            certDirs,
			LogDirs:             logDirs,
		},
	}, nil
}

// Status reports nginx state, host metrics, and the most recent apply.
func (c *Core) Status(ctx context.Context) (agentapi.Status, error) {
	ctx = nonNil(ctx)
	running, pid, _ := c.nginx.IsRunning(ctx)
	info, _ := c.nginx.Info(ctx)
	sample, err := c.metrics.Sample(ctx)
	if err != nil {
		return agentapi.Status{}, err
	}
	status := agentapi.Status{
		Nginx: agentapi.NginxStatus{
			Running:       running,
			PID:           pid,
			Version:       info.Version,
			UptimeSeconds: 0,
		},
		System: agentapi.SystemStatus{
			CPUPercent:    sample.CPUPercent,
			MemoryPercent: sample.MemoryPercent,
			DiskPercent:   sample.DiskPercent,
			Load1:         sample.Load1,
			Load5:         sample.Load5,
			Load15:        sample.Load15,
			Uptime:        sample.Uptime,
			CPUNum:        sample.CPUNum,
			MemoryTotal:   sample.MemoryTotal,
			DiskTotal:     sample.DiskTotal,
		},
	}
	c.journalMu.Lock()
	if len(c.journal) > 0 {
		last := c.journal[len(c.journal)-1]
		status.LastApply = &last
	}
	c.journalMu.Unlock()
	return status, nil
}

// Test runs `nginx -t`.
func (c *Core) Test(ctx context.Context) (agentapi.ControlResult, error) {
	result, err := c.nginx.Test(nonNil(ctx))
	if err != nil {
		return agentapi.ControlResult{}, controlError("test", err)
	}
	return toControlResult(result), nil
}

// Reload reloads nginx, starting it when it is not running.
func (c *Core) Reload(ctx context.Context) (agentapi.ControlResult, error) {
	result, err := c.nginx.Reload(nonNil(ctx))
	if err != nil {
		return agentapi.ControlResult{}, controlError("reload", err)
	}
	return toControlResult(result), nil
}

// Restart starts an asynchronous restart and returns its operation snapshot.
func (c *Core) Restart(ctx context.Context) (agentapi.Operation, error) {
	id, err := c.nginx.Restart(nonNil(ctx))
	if err != nil {
		return agentapi.Operation{}, controlError("restart", err)
	}
	operation, ok := c.nginx.Operation(id)
	if !ok {
		return agentapi.Operation{ID: id, Action: "restart", State: nginxc.OperationRunning, StartedAt: time.Now()}, nil
	}
	return toOperation(operation), nil
}

// Operation returns a restart snapshot.
func (c *Core) Operation(ctx context.Context, id string) (agentapi.Operation, bool) {
	operation, ok := c.nginx.Operation(id)
	if !ok {
		return agentapi.Operation{}, false
	}
	return toOperation(operation), true
}

// Apply validates and atomically applies a primitive plan. On a rejected nginx
// test or reload it restores the previous files.
func (c *Core) Apply(ctx context.Context, request *agentapi.ApplyRequest) (*agentapi.ApplyResult, error) {
	if request == nil {
		return nil, invalidRequest("apply request is required")
	}
	if err := request.Validate(); err != nil {
		return nil, invalidRequest(err.Error())
	}
	if !c.applyMu.TryLock() {
		return nil, newError(agentapi.CodeApplyInProgress, 409, "another apply is already running", nil, nil)
	}
	defer c.applyMu.Unlock()

	roots, _, _ := c.ensureLayout(c.nginx.Layout())
	tx := fsx.NewTransaction(fsx.LocalTarget{}, roots)
	result := &agentapi.ApplyResult{State: agentapi.ApplyStateNoop}

	for _, op := range request.Ops {
		if err := c.applyOp(tx, op, result); err != nil {
			return c.failApply(ctx, tx, request, result, err)
		}
	}

	if request.Nginx.Test {
		testResult, err := c.nginx.Test(ctx)
		if err != nil {
			return c.failApply(ctx, tx, request, result, newError(agentapi.CodeNginxTestFailed, 422,
				"run nginx test: "+err.Error(), nil, err))
		}
		result.Test = ptr(toControlResult(testResult))
		if !testResult.OK {
			return c.failApply(ctx, tx, request, result, newError(agentapi.CodeNginxTestFailed, 422,
				"nginx rejected the applied configuration", testResult, nil))
		}
	}

	if request.Nginx.Reload {
		reloadResult, err := c.nginx.Reload(ctx)
		if err != nil {
			return c.failApply(ctx, tx, request, result, newError(agentapi.CodeNginxReloadFailed, 500,
				"reload nginx: "+err.Error(), nil, err))
		}
		result.Reload = ptr(toControlResult(reloadResult))
		if !reloadResult.OK {
			return c.failReload(ctx, tx, request, result, reloadResult)
		}
	}

	result.Applied = append(result.Applied, changesToApplied(tx.Changes())...)
	if len(result.Applied) > 0 || request.Nginx.Test || request.Nginx.Reload {
		result.State = agentapi.ApplyStateApplied
	}
	c.record(request, result)
	return result, nil
}

func (c *Core) applyOp(tx *fsx.Transaction, op agentapi.FileOp, result *agentapi.ApplyResult) error {
	switch op.Type {
	case agentapi.OpWrite:
		content, err := op.DecodeContent()
		if err != nil {
			return invalidRequest(err.Error())
		}
		if op.ExpectedSHA256 != "" {
			current, readErr := c.readContained(op.Path)
			if readErr == nil && fileSHA256(current) == op.ExpectedSHA256 {
				result.Skipped = append(result.Skipped, agentapi.SkippedOp{Type: op.Type, Path: op.Path})
				return nil
			}
		}
		mode, err := op.ModeBits()
		if err != nil {
			return invalidRequest(err.Error())
		}
		changed, err := tx.Write(op.Path, content, mode)
		if err != nil {
			return mapFSError(err)
		}
		if !changed {
			result.Skipped = append(result.Skipped, agentapi.SkippedOp{Type: op.Type, Path: op.Path})
		}
		return nil
	case agentapi.OpDelete:
		if err := tx.Delete(op.Path, op.MissingOK); err != nil {
			return mapFSError(err)
		}
		return nil
	case agentapi.OpRemove:
		if err := tx.RemoveLink(op.Path, op.MissingOK); err != nil {
			return mapFSError(err)
		}
		return nil
	case agentapi.OpMkdir:
		mode, err := op.ModeBits()
		if err != nil {
			return invalidRequest(err.Error())
		}
		if err := tx.Mkdir(op.Path, mode); err != nil {
			return mapFSError(err)
		}
		return nil
	case agentapi.OpRename:
		if err := tx.Rename(op.From, op.To); err != nil {
			return mapFSError(err)
		}
		return nil
	case agentapi.OpSymlink:
		if err := tx.Symlink(op.Path, op.Target, op.Replace); err != nil {
			return mapFSError(err)
		}
		return nil
	default:
		return invalidRequest(fmt.Sprintf("unsupported operation type %q", op.Type))
	}
}

func (c *Core) failApply(ctx context.Context, tx *fsx.Transaction, request *agentapi.ApplyRequest,
	result *agentapi.ApplyResult, cause error,
) (*agentapi.ApplyResult, error) {
	rollbackErr := tx.Rollback()
	result.RolledBack = true
	result.State = agentapi.ApplyStateRolledBack
	if rollbackErr != nil {
		result.State = agentapi.ApplyStateDegraded
		result.Degraded = true
		c.logger.Error("apply rollback failed", "reason", request.Reason, "error", rollbackErr)
		c.record(request, result)
		return result, newError(agentapi.CodeInternal, 500,
			"apply failed and the rollback did not complete: "+rollbackErr.Error(), cause, errors.Join(cause, rollbackErr))
	}
	c.record(request, result)
	return result, cause
}

func (c *Core) failReload(ctx context.Context, tx *fsx.Transaction, request *agentapi.ApplyRequest,
	result *agentapi.ApplyResult, reloadResult nginxc.Result,
) (*agentapi.ApplyResult, error) {
	rollbackErr := tx.Rollback()
	result.RolledBack = true
	result.State = agentapi.ApplyStateRolledBack
	// Put the previous configuration back into the running process. A failure
	// here is degraded rather than a clean rollback.
	if testResult, err := c.nginx.Test(ctx); err == nil && testResult.OK {
		if restored, err := c.nginx.Reload(ctx); err == nil && restored.OK {
			c.record(request, result)
			return result, newError(agentapi.CodeNginxReloadFailed, 500,
				"nginx reload failed; the previous configuration was restored", reloadResult, nil)
		}
	}
	result.State = agentapi.ApplyStateDegraded
	result.Degraded = true
	c.record(request, result)
	details := map[string]any{"reload": reloadResult, "rollback_error": errorString(rollbackErr)}
	return result, newError(agentapi.CodeNginxReloadFailed, 500,
		"nginx reload failed and the previous configuration could not be reloaded", details, nil)
}

// ReadFile returns one allowlisted file. Large files are refused instead of
// being truncated.
func (c *Core) ReadFile(ctx context.Context, path string) (agentapi.FilePayload, error) {
	roots, _, _ := c.ensureLayout(c.nginx.Layout())
	if err := roots.Contain(path); err != nil {
		return agentapi.FilePayload{}, mapFSError(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return agentapi.FilePayload{}, mapOSError(err)
	}
	if info.IsDir() {
		return agentapi.FilePayload{}, invalidRequest("path is a directory")
	}
	if info.Size() > maxReadBytes {
		return agentapi.FilePayload{}, newError(agentapi.CodeTooLarge, 413, "file is too large to read", nil, nil)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return agentapi.FilePayload{}, mapOSError(err)
	}
	encoding := "utf8"
	value := string(content)
	if !utf8.Valid(content) {
		encoding = "base64"
		value = base64.StdEncoding.EncodeToString(content)
	}
	return agentapi.FilePayload{
		Path:     path,
		Content:  value,
		Encoding: encoding,
		SHA256:   fileSHA256(content),
		Size:     int64(len(content)),
		Mode:     fmt.Sprintf("%04o", info.Mode().Perm()),
	}, nil
}

// StatFile returns metadata for one allowlisted path.
func (c *Core) StatFile(ctx context.Context, path string) (agentapi.FileEntry, error) {
	roots, _, _ := c.ensureLayout(c.nginx.Layout())
	if err := roots.Contain(path); err != nil {
		return agentapi.FileEntry{}, mapFSError(err)
	}
	return statEntry(path)
}

// ListFiles lists an allowlisted directory.
func (c *Core) ListFiles(ctx context.Context, dir string) ([]agentapi.FileEntry, error) {
	roots, _, _ := c.ensureLayout(c.nginx.Layout())
	if err := roots.Contain(dir); err != nil {
		return nil, mapFSError(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, mapOSError(err)
	}
	result := make([]agentapi.FileEntry, 0, len(entries))
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		item, err := statEntry(path)
		if err != nil {
			continue
		}
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].IsDir != result[j].IsDir {
			return result[i].IsDir
		}
		return result[i].Name < result[j].Name
	})
	return result, nil
}

// ReadLogs reads a bounded page of an allowlisted log file.
func (c *Core) ReadLogs(ctx context.Context, path string, offset int64, limit int) (agentapi.LogPage, error) {
	c.ensureLayout(c.nginx.Layout())
	reader := c.logReader
	if reader == nil {
		return agentapi.LogPage{}, newError(agentapi.CodePathNotAllowed, 403, "no log directories are configured", nil, nil)
	}
	lines, next, size, err := reader.Read(path, offset, limit)
	if err != nil {
		return agentapi.LogPage{}, mapLogsError(err)
	}
	return agentapi.LogPage{Path: path, Lines: lines, Offset: next, Size: size, HasMore: next < size}, nil
}

// TailLogs streams an allowlisted log file.
func (c *Core) TailLogs(ctx context.Context, path string, writer io.Writer, follow bool) error {
	c.ensureLayout(c.nginx.Layout())
	reader := c.logReader
	if reader == nil {
		return newError(agentapi.CodePathNotAllowed, 403, "no log directories are configured", nil, nil)
	}
	if err := reader.Tail(ctx, path, writer, follow); err != nil {
		return mapLogsError(err)
	}
	return nil
}

// Journal returns recent apply records.
func (c *Core) Journal(ctx context.Context) (agentapi.Journal, error) {
	c.journalMu.Lock()
	defer c.journalMu.Unlock()
	entries := make([]agentapi.ApplyRecord, len(c.journal))
	copy(entries, c.journal)
	return agentapi.Journal{Entries: entries}, nil
}

func (c *Core) ensureLayout(layout nginxc.Layout) (fsx.Roots, []string, []string) {
	c.discoveryOnce.Do(func() {
		certDirs := uniqueAbs(append(append([]string{}, c.cfg.CertDirs...), layout.CertDirs...))
		logDirs := uniqueAbs(append(append([]string{}, c.cfg.LogDirs...), layout.LogDirs...))
		accessDirs := []string{}
		errorDirs := []string{}
		if info, _ := c.nginx.Info(context.Background()); info.AccessLogPath != "" {
			accessDirs = append(accessDirs, filepath.Dir(info.AccessLogPath))
		}
		if info, _ := c.nginx.Info(context.Background()); info.ErrorLogPath != "" {
			errorDirs = append(errorDirs, filepath.Dir(info.ErrorLogPath))
		}
		logDirs = uniqueAbs(append(append(logDirs, accessDirs...), errorDirs...))

		dirs := []string{
			layout.ConfigDir,
			layout.SitesAvailableDir,
			layout.SitesEnabledDir,
			layout.StreamsAvailableDir,
			layout.StreamsEnabledDir,
			c.cfg.MaintenanceDir,
			layout.MaintenanceDir,
		}
		dirs = append(dirs, certDirs...)
		dirs = append(dirs, logDirs...)
		c.roots = fsx.NewRoots(uniqueAbs(dirs)...)
		c.logDirs = logDirs
		c.certDirs = certDirs
		c.logReader = logs.New(logDirs)
	})
	return c.roots, c.logDirs, c.certDirs
}

func (c *Core) readContained(path string) ([]byte, error) {
	roots, _, _ := c.ensureLayout(c.nginx.Layout())
	if err := roots.Contain(path); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxReadBytes {
		return nil, errors.New("file is too large")
	}
	return os.ReadFile(path)
}

func (c *Core) record(request *agentapi.ApplyRequest, result *agentapi.ApplyResult) {
	record := agentapi.ApplyRecord{
		At:             time.Now().UTC(),
		Reason:         request.Reason,
		IdempotencyKey: request.IdempotencyKey,
		State:          result.State,
	}
	for _, applied := range result.Applied {
		if applied.Type != "write" {
			continue
		}
		record.Files = append(record.Files, agentapi.FileState{
			Path:   applied.Path,
			SHA256: applied.SHA256,
			Size:   applied.Size,
		})
	}
	c.journalMu.Lock()
	c.journal = append(c.journal, record)
	if len(c.journal) > c.journalMax {
		c.journal = c.journal[len(c.journal)-c.journalMax:]
	}
	payload, err := json.Marshal(agentapi.Journal{Entries: c.journal})
	c.journalMu.Unlock()
	if err != nil {
		c.logger.Error("encode apply journal", "error", err)
		return
	}
	if err := writePrivate(c.journalPath, payload); err != nil {
		c.logger.Error("persist apply journal", "error", err)
	}
}

func (c *Core) loadJournal() {
	content, err := os.ReadFile(c.journalPath)
	if err != nil {
		return
	}
	var journal agentapi.Journal
	if err := json.Unmarshal(content, &journal); err != nil {
		c.logger.Warn("agent journal is unreadable; starting a new one", "error", err)
		return
	}
	if len(journal.Entries) > c.journalMax {
		journal.Entries = journal.Entries[len(journal.Entries)-c.journalMax:]
	}
	c.journal = journal.Entries
}

func statEntry(path string) (agentapi.FileEntry, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return agentapi.FileEntry{}, mapOSError(err)
	}
	entry := agentapi.FileEntry{
		Name:    filepath.Base(path),
		Path:    path,
		IsDir:   info.IsDir(),
		Size:    info.Size(),
		Mode:    fmt.Sprintf("%04o", info.Mode().Perm()),
		ModTime: info.ModTime().UTC(),
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if target, err := os.Readlink(path); err == nil {
			entry.LinkTarget = target
		}
	}
	return entry, nil
}

func toControlResult(result nginxc.Result) agentapi.ControlResult {
	return agentapi.ControlResult{
		OK:       result.OK,
		Output:   result.Output,
		ExitCode: result.ExitCode,
		Level:    result.Level,
	}
}

func toOperation(operation nginxc.Operation) agentapi.Operation {
	return agentapi.Operation{
		ID:         operation.ID,
		Action:     operation.Action,
		State:      operation.State,
		Message:    operation.Message,
		ExitCode:   operation.ExitCode,
		StartedAt:  operation.StartedAt,
		FinishedAt: operation.FinishedAt,
	}
}

func changesToApplied(changes []fsx.Change) []agentapi.AppliedOp {
	result := make([]agentapi.AppliedOp, 0, len(changes))
	for _, change := range changes {
		result = append(result, agentapi.AppliedOp{
			Type:   change.Type,
			Path:   change.Path,
			Size:   change.Size,
			SHA256: change.SHA256,
		})
	}
	return result
}

func controlError(action string, err error) error {
	if errors.Is(err, nginxc.ErrOperationRunning) {
		return newError(agentapi.CodeConflict, 409, "another nginx operation is already running", nil, err)
	}
	return newError(agentapi.CodeInternal, 500, "run nginx "+action+": "+err.Error(), nil, err)
}

func mapFSError(err error) error {
	switch {
	case errors.Is(err, fsx.ErrPathNotAllowed):
		return newError(agentapi.CodePathNotAllowed, 403, err.Error(), nil, err)
	case errors.Is(err, fsx.ErrInvalidPath):
		return invalidRequest(err.Error())
	case errors.Is(err, fsx.ErrConflict):
		return newError(agentapi.CodeConflict, 409, err.Error(), nil, err)
	case errors.Is(err, os.ErrNotExist):
		return newError(agentapi.CodeNotFound, 404, err.Error(), nil, err)
	default:
		return newError(agentapi.CodeInternal, 500, err.Error(), nil, err)
	}
}

func mapOSError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return newError(agentapi.CodeNotFound, 404, "path not found", nil, err)
	}
	if errors.Is(err, os.ErrPermission) {
		return newError(agentapi.CodePathNotAllowed, 403, "permission denied", nil, err)
	}
	return newError(agentapi.CodeInternal, 500, err.Error(), nil, err)
}

func mapLogsError(err error) error {
	switch {
	case errors.Is(err, logs.ErrPathNotAllowed):
		return newError(agentapi.CodePathNotAllowed, 403, err.Error(), nil, err)
	case errors.Is(err, logs.ErrNotRegularFile):
		return invalidRequest(err.Error())
	case errors.Is(err, os.ErrNotExist):
		return newError(agentapi.CodeNotFound, 404, "log file not found", nil, err)
	default:
		return newError(agentapi.CodeInternal, 500, err.Error(), nil, err)
	}
}

func invalidRequest(message string) error {
	return newError(agentapi.CodeInvalidRequest, 400, message, nil, nil)
}

func fileSHA256(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func nonNil(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func uniqueAbs(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" || !filepath.IsAbs(path) {
			continue
		}
		clean := filepath.Clean(path)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		result = append(result, clean)
	}
	return result
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func ptr[T any](value T) *T {
	return &value
}

func writePrivate(path string, content []byte) error {
	dir := filepath.Dir(path)
	temporary, err := os.CreateTemp(dir, ".journal-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	defer os.Remove(name)
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// Error is a runtime failure carrying the stable agent wire code.
type Error struct {
	Code    string
	Status  int
	Message string
	Details any
	Err     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// AgentCode implements agentapi.CodedError.
func (e *Error) AgentCode() string { return e.Code }

// AgentHTTPStatus implements agentapi.CodedError.
func (e *Error) AgentHTTPStatus() int { return e.Status }

// AgentDetails implements agentapi.CodedError.
func (e *Error) AgentDetails() any { return e.Details }

func newError(code string, status int, message string, details any, err error) *Error {
	return &Error{Code: code, Status: status, Message: message, Details: details, Err: err}
}
