//go:build windows

package main

import "os"

// redirectStdoutToStderr swaps the Go variable on Windows, where the node
// module is not deployed.
func redirectStdoutToStderr() *os.File {
	out := os.Stdout
	os.Stdout = os.Stderr
	return out
}
