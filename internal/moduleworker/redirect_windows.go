//go:build windows

package moduleworker

import "os"

// redirectProtocolOutput falls back to swapping the Go variable on Windows,
// where the controller artifacts are not built.
func redirectProtocolOutput() *os.File {
	out := os.Stdout
	os.Stdout = os.Stderr
	return out
}
