package plugins

import (
	"context"
)

// localRunner adapts the controller-local module host to the nodemodule
// dispatcher, so a handler can run one action against either node kind.
type localRunner struct{}

func (localRunner) Ensure(ctx context.Context, name string) error {
	return ensureLocalModule(ctx, name)
}

func (localRunner) Run(ctx context.Context, name, action string, params map[string]any) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	return h.RunAction(ctx, name, action, params)
}
