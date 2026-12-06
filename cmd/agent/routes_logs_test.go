package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRoutesRegisterLogAndCertEndpoints checks that every new route is mounted
// behind node authentication (CONTRACT.md §3.1/§3.3).
func TestRoutesRegisterLogAndCertEndpoints(t *testing.T) {
	s := newRoutedTestServer(t)
	handler := s.routes()

	request := func(method, path string, body []byte, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		var reader *bytes.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		} else {
			reader = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, reader)
		if authenticated {
			req.Header.Set(legacySecretHeader, "test-node-secret")
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	t.Run("authenticated", func(t *testing.T) {
		if recorder := request(http.MethodGet, "/api/nginx_logs", nil, true); recorder.Code != http.StatusOK {
			t.Fatalf("GET /api/nginx_logs = %d: %s", recorder.Code, recorder.Body.String())
		}
		// The temporary confDir has no logs directory, so the page handler
		// reports a controller-compatible 500 instead of a 404.
		body, err := json.Marshal(nginxLogControl{Type: "access"})
		if err != nil {
			t.Fatalf("marshal control: %v", err)
		}
		if recorder := request(http.MethodPost, "/api/nginx_log/page?page=0", body, true); recorder.Code != http.StatusInternalServerError {
			t.Fatalf("POST /api/nginx_log/page = %d: %s", recorder.Code, recorder.Body.String())
		}
		if recorder := request(http.MethodGet, "/api/nginx_log/default_log_dir", nil, true); recorder.Code != http.StatusOK {
			t.Fatalf("GET /api/nginx_log/default_log_dir = %d", recorder.Code)
		}
		recorder := request(http.MethodGet, "/api/nginx_log/settings/advanced_indexing/status", nil, true)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET advanced_indexing/status = %d", recorder.Code)
		}
		var indexing struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &indexing); err != nil {
			t.Fatalf("decode indexing status: %v", err)
		}
		if indexing.Enabled {
			t.Fatalf("enabled = true, want false on an agent")
		}
		recorder = request(http.MethodGet, "/api/cert_sync", nil, true)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /api/cert_sync = %d", recorder.Code)
		}
		if !strings.Contains(recorder.Body.String(), `"records"`) {
			t.Fatalf("GET /api/cert_sync body = %s", recorder.Body.String())
		}
	})

	t.Run("unauthenticated", func(t *testing.T) {
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/api/nginx_logs"},
			{http.MethodPost, "/api/nginx_log/page?page=0"},
			{http.MethodGet, "/api/nginx_log/default_log_dir"},
			{http.MethodGet, "/api/nginx_log/settings/advanced_indexing/status"},
			{http.MethodGet, "/api/nginx_log"},
			{http.MethodGet, "/api/cert_sync"},
		} {
			recorder := request(tc.method, tc.path, nil, false)
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("%s %s = %d, want 403", tc.method, tc.path, recorder.Code)
			}
		}
	})

	t.Run("websocket", func(t *testing.T) {
		// Without the Upgrade handshake the auth wrapper runs first and then the
		// handler rejects the plain GET with 400.
		recorder := request(http.MethodGet, "/api/nginx_log", nil, true)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/nginx_log without upgrade = %d: %s", recorder.Code, recorder.Body.String())
		}
		// With the handshake the route is reachable but the stream still needs
		// a first control frame; dropping the connection must not hang the
		// process, so only the handshake is exercised here.
	})
}
