package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

type moduleWorker struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	mu     sync.Mutex
}

// RunAction executes an action, using a persistent JSON-lines worker when the
// module declares runtime "worker".
func (h *ModuleHost) RunAction(ctx context.Context, action string, params map[string]any) ([]byte, error) {
	h.mu.Lock()
	state := h.state
	env := append([]string(nil), h.env...)
	h.mu.Unlock()
	if !state.Enabled || !state.Active {
		return nil, errors.New("module is not enabled")
	}
	entry := filepath.Join(h.root, state.Name, state.Version, filepath.Base(state.Entry))
	body, _ := json.Marshal(map[string]any{"action": action, "params": params})
	if state.Runtime == "worker" {
		return h.runWorker(ctx, entry, env, body)
	}
	runCtx, cancel := context.WithTimeout(ctx, h.execTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, entry)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, errors.New(strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (h *ModuleHost) runWorker(ctx context.Context, entry string, env []string, request []byte) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		result, err := h.runWorkerOnce(ctx, entry, env, request)
		if err == nil {
			return result, nil
		}
		lastErr = err
		h.stopWorker()
	}
	return nil, lastErr
}

func (h *ModuleHost) runWorkerOnce(ctx context.Context, entry string, env []string, request []byte) ([]byte, error) {
	worker, err := h.workerFor(entry, env)
	if err != nil {
		return nil, err
	}
	worker.mu.Lock()
	defer worker.mu.Unlock()
	if _, err := worker.stdin.Write(append(request, '\n')); err != nil {
		h.stopWorker()
		return nil, err
	}
	type result struct {
		line []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := worker.stdout.ReadBytes('\n')
		ch <- result{line: line, err: err}
	}()
	select {
	case result := <-ch:
		if result.err != nil {
			h.stopWorker()
			return nil, result.err
		}
		return bytes.TrimSpace(result.line), nil
	case <-ctx.Done():
		h.stopWorker()
		return nil, ctx.Err()
	case <-time.After(10 * time.Minute):
		h.stopWorker()
		return nil, errors.New("module worker timeout")
	}
}

func (h *ModuleHost) workerFor(entry string, env []string) (*moduleWorker, error) {
	h.workerMu.Lock()
	defer h.workerMu.Unlock()
	for len(h.workers) < 2 {
		w, err := h.startWorker(entry, env)
		if err != nil {
			if len(h.workers) > 0 {
				break
			}
			return nil, err
		}
		h.workers = append(h.workers, w)
	}
	if len(h.workers) == 0 {
		return nil, errors.New("module worker is unavailable")
	}
	index := h.workerNext % uint64(len(h.workers))
	h.workerNext++
	return h.workers[index], nil
}

func (h *ModuleHost) startWorker(entry string, env []string) (*moduleWorker, error) {
	cmd := exec.Command(entry)
	cmd.Env = append(os.Environ(), env...)
	cmd.Env = append(cmd.Env, "NGINX_UI_MODULE_WORKER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &moduleWorker{cmd: cmd, stdin: stdin, stdout: bufio.NewReaderSize(stdout, 64<<10)}, nil
}

// StopWorker stops a persistent worker; the next action starts a fresh one.
func (h *ModuleHost) StopWorker() { h.stopWorker() }

func (h *ModuleHost) stopWorker() {
	h.workerMu.Lock()
	pool := h.workers
	h.workers = nil
	h.workerNext = 0
	h.workerMu.Unlock()
	for _, worker := range pool {
		_ = worker.stdin.Close()
		_ = worker.cmd.Process.Kill()
		_ = worker.cmd.Wait()
	}
}

var _ agentapi.ModuleActionRequest
