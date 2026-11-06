package plugins

import (
	"context"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
)

// RunLocalApply writes controller-local files through the nginx-apply module.
func RunLocalApply(ctx context.Context, request agentapi.ApplyRequest) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if err := ensureLocalModule(ctx, "nginx-apply"); err != nil {
		return nil, err
	}
	return h.RunAction(ctx, "nginx-apply", "apply", map[string]any{"ops": request.Ops, "nginx": request.Nginx})
}
