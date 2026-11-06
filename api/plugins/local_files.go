package plugins

import (
	"context"
)

// RunLocalFiles reads a controller-local file through the nginx-files module.
func RunLocalFiles(ctx context.Context, action string, params map[string]any) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	name := "nginx-files"
	if _, err := h.Executable(name); err != nil {
		if err := installLocalModule(ctx, h, name, "files", "nginx-files-module", map[string]string{
			"NGINX_UI_FILE_ROOTS": "/etc/nginx,/var/log/nginx,/etc/letsencrypt",
		}); err != nil {
			return nil, err
		}
	}
	return h.RunAction(ctx, name, action, params)
}
