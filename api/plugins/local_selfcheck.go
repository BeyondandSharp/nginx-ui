package plugins

import (
	"context"
)

// RunLocalSelfCheck executes the controller-local self-check module. The
// controller is also a node, so it uses the same module contract as any other
// core.
func RunLocalSelfCheck(ctx context.Context) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if err := ensureLocalModule(ctx, "nginx-selfcheck"); err != nil {
		return nil, err
	}
	return h.RunAction(ctx, "nginx-selfcheck", "self_check.run", nil)
}
