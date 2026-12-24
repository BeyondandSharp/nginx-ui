//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/upstream/probe"
)

// isRestoreRootPath reports whether confDir is a root directory the restore
// handler must never replace: a drive root, a UNC share root or the root of
// the current drive.
func isRestoreRootPath(confDir string) bool {
	return isWindowsRestoreRoot(confDir)
}

// acceptsProbeSocketPath reports whether path is a local socket path the probe
// accepts on Windows: an absolute /... path, a named pipe or a UNC path.
func acceptsProbeSocketPath(path string) bool {
	return strings.HasPrefix(path, "/") || isWindowsLocalSocketPath(path)
}

// probeSockets probes every normalized socket. TCP and AF_UNIX sockets go
// through the shared probe package; named pipes need the Windows pipe API
// because Go's net package has no named pipe transport.
func probeSockets(ctx context.Context, sockets []string) map[string]*probe.Status {
	plain := make([]string, 0, len(sockets))
	pipes := make([]string, 0, len(sockets))
	for _, socket := range sockets {
		if windowsPipeName(socket) != "" {
			pipes = append(pipes, socket)
		} else {
			plain = append(plain, socket)
		}
	}
	pipeResults := make(chan map[string]*probe.Status, 1)
	go func() {
		pipeResults <- probeWindowsPipes(ctx, pipes)
	}()
	results := probe.PlainContext(ctx, plain)
	for socket, status := range <-pipeResults {
		results[socket] = status
	}
	return results
}

// windowsPipeName returns the named pipe path for socket, or "" when socket
// is not a named pipe. The unix: prefix nginx uses for local upstreams is
// dropped like the shared probe package does.
func windowsPipeName(socket string) string {
	path := strings.TrimPrefix(socket, "unix:")
	if isWindowsNamedPipePath(path) {
		return path
	}
	return ""
}

// probeWindowsPipes probes a batch of named pipes with the same bounds as
// probe.PlainContext: at most probe.MaxConcurrentWorker at once and
// probe.MaxTimeout per socket.
func probeWindowsPipes(ctx context.Context, sockets []string) map[string]*probe.Status {
	result := make(map[string]*probe.Status, len(sockets))
	workers := make(chan struct{}, probe.MaxConcurrentWorker)
	var wg sync.WaitGroup
	for _, socket := range sockets {
		select {
		case workers <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return result
		}
		status := &probe.Status{}
		result[socket] = status
		wg.Add(1)
		go func(socket string, status *probe.Status) {
			defer func() {
				wg.Done()
				<-workers
			}()
			start := time.Now()
			if !probeWindowsPipe(ctx, windowsPipeName(socket)) {
				return
			}
			status.Online = true
			status.Latency = float32(time.Since(start)) / float32(time.Millisecond)
		}(socket, status)
	}
	wg.Wait()
	return result
}

// probeWindowsPipe connects to one named pipe and closes it right away. A
// pipe server is reachable when opening the pipe succeeds. The open runs in a
// goroutine so a stalled remote pipe cannot outlive the per-socket timeout.
func probeWindowsPipe(ctx context.Context, name string) bool {
	timer := time.NewTimer(probe.MaxTimeout)
	defer timer.Stop()
	opened := make(chan bool, 1)
	go func() {
		file, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			opened <- false
			return
		}
		_ = file.Close()
		opened <- true
	}()
	select {
	case ok := <-opened:
		return ok
	case <-timer.C:
		return false
	case <-ctx.Done():
		return false
	}
}

// resolveNginxPath resolves a path reported by `nginx -V` against the nginx
// executable directory. The official Windows build reports relative configure
// paths such as conf/nginx.conf and logs/access.log, and nginx resolves them
// from the directory that holds nginx.exe.
func resolveNginxPath(exeDir, reportedPath string) string {
	if reportedPath == "" || exeDir == "" || isWindowsAbsPath(reportedPath) {
		return reportedPath
	}
	return filepath.Join(exeDir, reportedPath)
}

// pathTextContains reports whether nginx configuration text contains fragment.
// Windows paths are case-insensitive, so the match ignores case.
func pathTextContains(content, fragment string) bool {
	return containsFold(content, fragment)
}
