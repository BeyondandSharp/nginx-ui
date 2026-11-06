package helper

import (
	"github.com/0xJacky/Nginx-UI/internal/pathutil"
	"github.com/uozi-tech/cosy/logger"
)

// IsUnderDirectory checks if the path is under the directory. It keeps the
// controller's logging behavior while the containment logic lives in
// internal/pathutil, which the runtime core can use without the controller's
// dependency graph.
func IsUnderDirectory(path, directory string) bool {
	ok, err := pathutil.IsUnderDirectoryE(path, directory)
	if err != nil {
		logger.Error(err)
		return false
	}
	return ok
}
