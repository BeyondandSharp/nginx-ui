package transport

import (
	"net/http"
	"strings"
)

// NewHTTPClient returns the default HTTP client when no proxy is configured,
// or a client whose transport uses the proxy.
func NewHTTPClient(proxy string) (*http.Client, error) {
	if strings.TrimSpace(proxy) == "" {
		return http.DefaultClient, nil
	}

	clientTransport, err := NewTransport(WithProxy(proxy))
	if err != nil {
		return nil, err
	}

	return &http.Client{Transport: clientTransport}, nil
}
