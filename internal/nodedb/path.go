package nodedb

import (
	"fmt"
	"path/filepath"
	"strings"
)

// CorePath returns the database path owned by a full core for nodeKey:
// <dataRoot>/node-db/<nodeKey>/node.db.
func CorePath(dataRoot, nodeKey string) string {
	return filepath.Join(dataRoot, "node-db", nodeKey, "node.db")
}

// AgentPath returns the database path owned by an agent module for nodeKey:
// <moduleDataRoot>/<nodeKey>/node.db.
func AgentPath(moduleDataRoot, nodeKey string) string {
	return filepath.Join(moduleDataRoot, nodeKey, "node.db")
}

// validateNodeKey rejects keys that are empty or could escape the data
// directory when passed to CorePath or AgentPath.
func validateNodeKey(nodeKey string) error {
	switch {
	case nodeKey == "":
		return fmt.Errorf("%w: node key is empty", ErrInvalidNodeKey)
	case nodeKey == "." || nodeKey == "..":
		return fmt.Errorf("%w: %q is not a valid path element", ErrInvalidNodeKey, nodeKey)
	case strings.ContainsAny(nodeKey, "/\\"):
		return fmt.Errorf("%w: %q contains a path separator", ErrInvalidNodeKey, nodeKey)
	case strings.ContainsRune(nodeKey, 0):
		return fmt.Errorf("%w: %q contains a NUL byte", ErrInvalidNodeKey, nodeKey)
	}
	return nil
}
