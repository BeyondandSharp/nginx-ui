//go:build !windows

package main

// nginxProcessName is the process name findProcessIDs matches on Unix.
const nginxProcessName = "nginx"

// useStartStopDaemon enables the start-stop-daemon restart path used by
// OpenWrt and similar init systems.
const useStartStopDaemon = true

// restartFallbackExitCode is the exit status used when the configured service
// restart command is missing or cannot be started. Unix init systems respawn
// the agent on any exit.
const restartFallbackExitCode = 0

// terminateNginxProcess force-terminates a running nginx. Unix waits for
// `nginx -s quit` (or start-stop-daemon's retry) to stop it, so there is
// nothing to do here.
func terminateNginxProcess(pid int) {}

// startNginxProcess starts nginx. On Unix nginx daemonizes itself, so a
// synchronous run returns once the master has started and leaves nginx
// running.
func startNginxProcess(n *nginxController, sbin string) (string, error) {
	return n.run(sbin)
}

// windowsNginxBinaryFallback is only used on Windows.
func windowsNginxBinaryFallback(cfg *agentConfig) string { return "" }
