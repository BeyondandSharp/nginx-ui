package plugins

import (
	"context"
)

// RunLocalFiles reads a controller-local file through the files module.
func RunLocalFiles(ctx context.Context, action string, params map[string]any) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if err := ensureLocalModule(ctx, "files"); err != nil {
		return nil, err
	}
	return h.RunAction(ctx, "files", action, params)
}
