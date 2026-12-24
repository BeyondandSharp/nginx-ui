//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// openLogFileOS opens path read-only with FILE_SHARE_DELETE, so an nginx log
// rotation (rename or delete) succeeds while the handle is open. Windows denies
// the other open by default, which would block rotation until the handle is
// closed.
func openLogFileOS(path string) (*os.File, error) {
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}
