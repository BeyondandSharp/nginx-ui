//go:build !windows

package main

import (
	"os"
	"syscall"
)

// redirectStdoutToStderr duplicates fd 1 for the protocol frames and then
// points fd 1 at stderr. Swapping the os.Stdout variable alone is not enough:
// libraries such as GORM and the cosy logger capture the process stdout file at
// package init, and their logs would otherwise corrupt the protocol stream. The
// duplicated file keeps the original pipe.
func redirectStdoutToStderr() *os.File {
	dup, err := syscall.Dup(int(os.Stdout.Fd()))
	if err != nil {
		out := os.Stdout
		os.Stdout = os.Stderr
		return out
	}
	protocol := os.NewFile(uintptr(dup), "stdout.protocol")
	if err := syscall.Dup2(int(os.Stderr.Fd()), int(os.Stdout.Fd())); err != nil {
		os.Stdout = os.Stderr
		return protocol
	}
	os.Stdout = os.Stderr
	return protocol
}
