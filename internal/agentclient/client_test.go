package agentclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/model"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return newClient(&model.Node{Name: "edge", URL: server.URL}, base, server.Client())
}

func TestInfoDecodesEnvelope(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != agentapi.PathInfo {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.Info{
			AgentVersion: "1.0.0",
			InstanceID:   "instance",
			Capabilities: []string{"test_capability"},
		}})
	})
	info, err := client.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.AgentVersion != "1.0.0" || info.InstanceID != "instance" {
		t.Fatalf("info = %+v", info)
	}
}

func TestApplySendsIdempotencyAndBody(t *testing.T) {
	var received agentapi.ApplyRequest
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != agentapi.PathApply {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.ApplyResult{State: agentapi.ApplyStateApplied}})
	})
	result, err := client.Apply(context.Background(), &agentapi.ApplyRequest{
		Reason: "site",
		Ops:    []agentapi.FileOp{{Type: agentapi.OpWrite, Path: "/etc/nginx/nginx.conf", Content: "x"}},
		Nginx:  agentapi.NginxApplyOptions{Test: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.State != agentapi.ApplyStateApplied {
		t.Fatalf("result = %+v", result)
	}
	if received.IdempotencyKey == "" {
		t.Fatal("idempotency key was not set")
	}
	if len(received.Ops) != 1 || !received.Nginx.Test {
		t.Fatalf("request = %+v", received)
	}
}

func TestErrorMapping(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(agentapi.ErrorResponse{Error: agentapi.ErrorBody{
			Code:    agentapi.CodeApplyInProgress,
			Message: "busy",
		}})
	})
	_, err := client.Status(context.Background())
	var agentErr *Error
	if !errors.As(err, &agentErr) {
		t.Fatalf("error = %v", err)
	}
	if agentErr.StatusCode != http.StatusConflict || agentErr.Code != agentapi.CodeApplyInProgress {
		t.Fatalf("error = %+v", agentErr)
	}
}

func TestNewRejectsFullNode(t *testing.T) {
	if _, err := New(&model.Node{Kind: model.NodeKindFull, URL: "https://example.com"}); err == nil || !strings.Contains(err.Error(), "not a runtime") {
		t.Fatalf("error = %v", err)
	}
}

func TestApplyRetriesApplyInProgress(t *testing.T) {
	attempts := 0
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(agentapi.ErrorResponse{Error: agentapi.ErrorBody{
				Code:    agentapi.CodeApplyInProgress,
				Message: "busy",
			}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.ApplyResult{State: agentapi.ApplyStateApplied}})
	})
	result, err := client.Apply(context.Background(), &agentapi.ApplyRequest{
		Ops:   []agentapi.FileOp{{Type: agentapi.OpWrite, Path: "/etc/nginx/nginx.conf", Content: "x"}},
		Nginx: agentapi.NginxApplyOptions{Test: true},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if result.State != agentapi.ApplyStateApplied || attempts != 2 {
		t.Fatalf("result = %+v, attempts = %d", result, attempts)
	}
}
