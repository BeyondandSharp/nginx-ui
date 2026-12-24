//go:build !windows

package main

import (
	"fmt"
	"io"
	"log"
)

// runServiceCommand handles the "service" subcommand. Service mode is a
// Windows feature only.
func runServiceCommand(args []string, stdout, stderr io.Writer) int {
	fmt.Fprintln(stderr, "not supported on this platform")
	return 2
}

// isWindowsService reports whether the process was started by the Windows
// Service Control Manager, which can only happen on Windows.
func isWindowsService() bool { return false }

// newServiceLogger is only used in Windows service mode.
func newServiceLogger(confPath string) (*log.Logger, func()) { return nil, func() {} }

// runAgentAsService is only called in Windows service mode.
func runAgentAsService(agent *agentRuntime) error { return nil }
