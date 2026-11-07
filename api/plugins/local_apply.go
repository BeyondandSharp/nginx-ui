package plugins

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// RunLocalApply writes controller-local files through the files module.
func RunLocalApply(ctx context.Context, request agentapi.ApplyRequest) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if err := ensureLocalModule(ctx, "files"); err != nil {
		return nil, err
	}
	return h.RunAction(ctx, "files", "apply", map[string]any{"ops": request.Ops, "nginx": request.Nginx})
}
