package nodedb

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestPathHelpers(t *testing.T) {
	dataRoot := filepath.Join("var", "lib", "nginx-ui")
	if got, want := CorePath(dataRoot, "node-1"), filepath.Join(dataRoot, "node-db", "node-1", "node.db"); got != want {
		t.Errorf("CorePath = %q, want %q", got, want)
	}
	moduleDataRoot := filepath.Join("var", "lib", "module-data")
	if got, want := AgentPath(moduleDataRoot, "node-1"), filepath.Join(moduleDataRoot, "node-1", "node.db"); got != want {
		t.Errorf("AgentPath = %q, want %q", got, want)
	}
}

func TestOpenRejectsInvalidNodeKey(t *testing.T) {
	badKeys := []string{"", ".", "..", "a/b", "a" + string(rune(92)) + "b"}
	for _, nodeKey := range badKeys {
		path := filepath.Join(t.TempDir(), "node.db")
		if _, err := Open(context.Background(), Config{Path: path, NodeKey: nodeKey}); !errors.Is(err, ErrInvalidNodeKey) {
			t.Errorf("Open with node key %q error = %v, want ErrInvalidNodeKey", nodeKey, err)
		}
	}
}
