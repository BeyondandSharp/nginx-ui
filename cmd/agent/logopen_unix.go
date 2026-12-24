//go:build !windows

package main

import "os"

// openLogFileOS opens path read-only. Unix lets other processes rename or
// delete a file that is open, so os.Open is enough.
func openLogFileOS(path string) (*os.File, error) {
	return os.Open(path)
}
