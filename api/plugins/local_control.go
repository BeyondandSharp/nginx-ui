package plugins

import (
	"context"
)

// RunLocalControl executes a controller-local Nginx control action.
func RunLocalControl(ctx context.Context, action string) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if err := ensureLocalModule(ctx, "nginx-control"); err != nil {
		return nil, err
	}
	return h.RunAction(ctx, "nginx-control", action, nil)
}
