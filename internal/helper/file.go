package helper

import "github.com/0xJacky/Nginx-UI/internal/pathutil"

// FileExists reports whether the path exists.
func FileExists(filepath string) bool {
	return pathutil.FileExists(filepath)
}

// SymbolLinkExists reports whether the path exists, including a dangling link.
func SymbolLinkExists(filepath string) bool {
	return pathutil.SymbolLinkExists(filepath)
}
