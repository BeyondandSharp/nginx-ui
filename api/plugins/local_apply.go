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
	name := "nginx-apply"
	if _, err := h.Executable(name); err != nil {
		if err := installLocalModule(ctx, h, name, "apply", "nginx-apply-module", map[string]string{
			"NGINX_UI_FILE_ROOTS": "/etc/nginx,/var/log/nginx,/etc/letsencrypt",
			"NGINX_CONF_PATH":     "/etc/nginx/nginx.conf",
			"NGINX_SBIN_PATH":     "/usr/sbin/nginx",
		}); err != nil {
			return nil, err
		}
	}
	return h.RunAction(ctx, name, "apply", map[string]any{"ops": request.Ops, "nginx": request.Nginx})
}
