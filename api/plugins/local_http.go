package plugins

import (
	"context"
	"errors"
)

// RunLocalHTTP invokes one local plugin route with HTTP semantics.
func RunLocalHTTP(ctx context.Context, name, method, path, query string, body []byte) ([]byte, error) {
	h, err := getHost()
	if err != nil {
		return nil, err
	}
	if !h.Permission(name, "http") {
		return nil, errors.New("plugin lacks the http permission")
	}
	return h.InvokeHTTP(ctx, name, method, path, query, body)
}
