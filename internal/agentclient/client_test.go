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

func TestModuleSettingsRoundTrip(t *testing.T) {
	var putBody agentapi.ModuleSettingsRequest
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != agentapi.PathModuleSettings {
			t.Errorf("path = %s", r.URL.Path)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if r.URL.Query().Get("name") != "demo" {
				t.Errorf("query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.ModuleSettingsPayload{
				Settings: []agentapi.ModuleSetting{{Key: "resolver", Title: "DNS resolver"}},
				Values:   map[string]string{"resolver": "1.1.1.1"},
			}})
		case http.MethodPut:
			if err := json.NewDecoder(r.Body).Decode(&putBody); err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.ModuleSettingsPayload{
				Settings: []agentapi.ModuleSetting{{Key: "resolver", Title: "DNS resolver"}},
				Values:   putBody.Values,
			}})
		default:
			t.Errorf("method = %s", r.Method)
		}
	})

	payload, err := client.ModuleSettings(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if payload.Values["resolver"] != "1.1.1.1" || len(payload.Settings) != 1 {
		t.Fatalf("payload = %+v", payload)
	}

	saved, err := client.SaveModuleSettings(context.Background(), "demo", map[string]string{"resolver": "9.9.9.9"})
	if err != nil {
		t.Fatal(err)
	}
	if putBody.Name != "demo" || putBody.Values["resolver"] != "9.9.9.9" {
		t.Fatalf("put body = %+v", putBody)
	}
	if saved.Values["resolver"] != "9.9.9.9" {
		t.Fatalf("saved = %+v", saved)
	}
}

func TestUninstallModuleSendsName(t *testing.T) {
	var body agentapi.ModuleDisableRequest
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != agentapi.PathModuleUninstall {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.ModuleState{Name: "demo", Installed: false}})
	})
	state, err := client.UninstallModule(context.Background(), "demo", true)
	if err != nil {
		t.Fatal(err)
	}
	if body.Name != "demo" || !body.Cascade || state.Name != "demo" || state.Installed {
		t.Fatalf("body = %+v state = %+v", body, state)
	}
}

func TestNginxControlRoundTrip(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case agentapi.PathNginxTest, agentapi.PathNginxReload:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.ControlResult{OK: true, Output: "ok", Level: "success"}})
		case agentapi.PathNginxRestart:
			_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.Operation{ID: "op-1", Action: "restart", State: "running"}})
		case agentapi.PathOperations:
			if r.URL.Query().Get("id") != "op-1" {
				t.Errorf("query = %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": agentapi.Operation{ID: "op-1", Action: "restart", State: "succeeded"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})

	result, err := client.Test(context.Background())
	if err != nil || !result.OK {
		t.Fatalf("test result = %+v, err = %v", result, err)
	}
	reload, err := client.Reload(context.Background())
	if err != nil || !reload.OK {
		t.Fatalf("reload result = %+v, err = %v", reload, err)
	}
	operation, err := client.Restart(context.Background())
	if err != nil || operation.ID != "op-1" {
		t.Fatalf("restart = %+v, err = %v", operation, err)
	}
	snapshot, err := client.Operation(context.Background(), "op-1")
	if err != nil || snapshot.State != "succeeded" {
		t.Fatalf("operation = %+v, err = %v", snapshot, err)
	}
}
