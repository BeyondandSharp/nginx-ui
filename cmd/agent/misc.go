package main

import "strings"

// This file holds the pure path helpers shared by the restore, selfcheck and
// probe handlers. The Windows path forms are classified here, without build
// tags, so they can be tested on every platform while the platform files
// decide whether to use them.

// isASCIILetter reports whether c is an ASCII letter, the only form Windows
// accepts as a drive letter in the paths handled here.
func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// isWindowsRestoreRoot reports whether path names a root directory on Windows
// that a restore must never replace: the root of the current drive (`\`), a
// volume root such as `C:\`, or a UNC share root such as `\\server\share` or
// `\\server\share\`. Extended-length forms (`\\?\C:\`, `\\?\UNC\server\share`)
// are recognised as well. It expects a Windows path and also accepts forward
// slashes.
func isWindowsRestoreRoot(path string) bool {
	path = strings.ReplaceAll(path, "/", `\`)
	if path == "" || path == "." || path == `\` || path == `\\` {
		return true
	}
	lower := strings.ToLower(path)
	switch {
	case strings.HasPrefix(lower, `\\?\unc\`):
		return isWindowsUNCRoot(path[len(`\\?\unc\`):])
	case strings.HasPrefix(lower, `\\?\`), strings.HasPrefix(lower, `\\.\`):
		return isWindowsRestoreRoot(path[4:])
	}
	if len(path) >= 2 && isASCIILetter(path[0]) && path[1] == ':' {
		// C:\ is the volume root; a bare drive specification C: or C:. names
		// the current directory of that drive and is just as unsafe. A drive
		// with a path component below the root is allowed.
		rest := path[2:]
		return rest == "" || rest == "." || rest == `\`
	}
	if strings.HasPrefix(path, `\\`) {
		return isWindowsUNCRoot(path[2:])
	}
	return false
}

// isWindowsUNCRoot reports whether rest, the part of a UNC path after the
// leading `\\`, names only a server and a share.
func isWindowsUNCRoot(rest string) bool {
	server, tail, found := strings.Cut(rest, `\`)
	if !found || server == "" || server == "." || server == "?" {
		return false
	}
	share, remainder, _ := strings.Cut(tail, `\`)
	return share != "" && remainder == ""
}

// isWindowsAbsPath reports whether path is absolute in Windows syntax: a drive
// root such as `C:\` or `C:/`, a UNC path or an extended-length or device path
// starting with `\\` (or `//`). A drive-relative path such as `C:logs` is not
// absolute.
func isWindowsAbsPath(path string) bool {
	if len(path) >= 2 && (path[0] == '\\' || path[0] == '/') &&
		(path[1] == '\\' || path[1] == '/') {
		return true
	}
	return len(path) >= 3 && isASCIILetter(path[0]) && path[1] == ':' &&
		(path[2] == '\\' || path[2] == '/')
}

// isWindowsNamedPipePath reports whether path names a Windows named pipe:
// `\\.\pipe\<name>` on this machine or `\\<server>\pipe\<name>` on another.
func isWindowsNamedPipePath(path string) bool {
	if !strings.HasPrefix(path, `\\`) {
		return false
	}
	server, rest, found := strings.Cut(path[2:], `\`)
	if !found || server == "" || server == "?" {
		return false
	}
	share, name, found := strings.Cut(rest, `\`)
	return found && strings.EqualFold(share, "pipe") && name != "" &&
		!strings.ContainsRune(name, '\\')
}

// isWindowsUNCPath reports whether path is a UNC path: `\\<server>\<share>`
// or a path below it. Device namespaces such as `\\.\` and `\\?\` are not UNC
// paths.
func isWindowsUNCPath(path string) bool {
	if !strings.HasPrefix(path, `\\`) || len(path) < 3 {
		return false
	}
	server, rest, found := strings.Cut(path[2:], `\`)
	if !found || server == "" || server == "." || server == "?" {
		return false
	}
	share, _, _ := strings.Cut(rest, `\`)
	return share != ""
}

// isWindowsLocalSocketPath reports whether path is a Windows local socket
// address the agent probe accepts: a named pipe or a UNC path.
func isWindowsLocalSocketPath(path string) bool {
	return isWindowsNamedPipePath(path) || isWindowsUNCPath(path)
}

// containsFold reports whether s contains substr ignoring case. Windows paths
// are case-insensitive, unlike Unix paths.
func containsFold(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}
