//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

// nginxProcessName is the process image name findProcessIDs matches on
// Windows.
const nginxProcessName = "nginx.exe"

// useStartStopDaemon is false: start-stop-daemon does not exist on Windows.
const useStartStopDaemon = false

// restartFallbackExitCode makes the Service Control Manager treat an upgrade
// exit without a usable restart command as a failure, so its recovery action
// restarts the agent.
const restartFallbackExitCode = 1

// windowsNginxBinaryFallback returns nginx.exe inside the prefix hinted by
// [nginx] ConfigDir when NginxSbinPath is empty and nginx is not on PATH.
func windowsNginxBinaryFallback(cfg *agentConfig) string {
	for _, candidate := range nginxBinaryFallbackCandidates(runtime.GOOS, cfg.NginxConfigDir) {
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

// terminateNginxProcess kills pid and its child processes. nginx for Windows
// spawns worker processes, so taskkill /T is preferred; TerminateProcess is the
// fallback when taskkill is unavailable or fails.
func terminateNginxProcess(pid int) {
	pids := make([]int, 0, 1)
	if pid > 0 {
		pids = append(pids, pid)
	} else {
		pids = append(pids, findProcessIDs(nginxProcessName)...)
	}
	for _, target := range pids {
		if target <= 0 {
			continue
		}
		if _, err := exec.LookPath("taskkill"); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			cmd := exec.CommandContext(ctx, "taskkill", taskkillArgs(target)...)
			detachCommand(cmd)
			err := cmd.Run()
			cancel()
			if err == nil {
				continue
			}
		}
		handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(target))
		if err != nil {
			continue
		}
		_ = windows.TerminateProcess(handle, 1)
		_ = windows.CloseHandle(handle)
	}
}

// startNginxProcess starts nginx without waiting for it: nginx for Windows does
// not daemonize. The process runs with its working directory set to the nginx
// prefix, with stdio redirected to the nginx log files (or NUL), detached from
// the agent, and the start succeeds once the PID file names a live process.
func startNginxProcess(n *nginxController, sbin string) (string, error) {
	cmd := exec.Command(sbin)
	if prefix := n.prefix(); prefix != "" && prefix != "." {
		cmd.Dir = prefix
	}
	stdin, stdout, stderr, closeFiles := openNginxStdio(n)
	defer closeFiles()
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	detachCommand(cmd)
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start nginx: %w", err)
	}

	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	deadline := time.Now().Add(nginxCommandTimeout)
	for {
		select {
		case err := <-exited:
			if err != nil {
				return "", fmt.Errorf("nginx exited during startup: %w", err)
			}
			return "", errors.New("nginx exited during startup")
		default:
		}
		if n.pid() > 0 {
			return "", nil
		}
		// Without a known PID file path, accept a live nginx.exe process.
		if n.pidPath() == "" && len(findProcessIDs(nginxProcessName)) > 0 {
			return "", nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("nginx did not start within %s", nginxCommandTimeout)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// openNginxStdio redirects nginx's stdio to its access and error logs, falling
// back to NUL for any path that cannot be opened. The caller closes the
// returned files after the child has inherited them.
func openNginxStdio(n *nginxController) (stdin, stdout, stderr *os.File, cleanup func()) {
	files := make([]*os.File, 0, 3)
	open := func(path string) *os.File {
		if path == "" {
			return nil
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil
		}
		files = append(files, file)
		return file
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err == nil {
		files = append(files, null)
	}
	stdin = null
	stdout = open(n.accessLogPath())
	if stdout == nil {
		stdout = null
	}
	stderr = open(n.errorLogPath())
	if stderr == nil {
		stderr = null
	}
	cleanup = func() {
		for _, file := range files {
			_ = file.Close()
		}
	}
	return stdin, stdout, stderr, cleanup
}
