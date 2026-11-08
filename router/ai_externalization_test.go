//go:build unembed

package router

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	aistore "github.com/0xJacky/Nginx-UI/internal/modules/ai/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
)

// aiTestEnvironment bundles the database, the AI storage provider and the
// installed artifact of one AI matrix test.
type aiTestEnvironment struct {
	user       *model.User
	token      string
	readToken  string
	writeToken string
	mcpToken   string
	confDir    string
}

// setupAIExternalization prepares the database, the core-owned AI storage
// provider and the AI artifact. The kernel bootstrap registers the provider on
// a real core; tests do the same explicitly because they do not run the boot
// sequence.
func setupAIExternalization(t *testing.T) *aiTestEnvironment {
	t.Helper()
	originalCryptoSecret := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	originalConfigDir := settings.NginxSettings.ConfigDir
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCryptoSecret
		settings.NodeSettings.InstanceID = originalInstanceID
		settings.NginxSettings.ConfigDir = originalConfigDir
	})
	// The configuration provider persists chat-model edits into app.ini and
	// the artifact validates session paths against the nginx configuration
	// directory exported in its manifest environment. Init reloads the
	// settings sections, so set the values it may reset afterwards.
	setupAISettingsFile(t)
	settings.CryptoSettings.Secret = "ai-externalization-test-verifier-key"
	settings.NodeSettings.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	confDir := t.TempDir()
	settings.NginxSettings.ConfigDir = confDir

	currentUser := setupRouterTestEnvironment(t)
	database := model.UseDB()
	require.NoError(t, database.AutoMigrate(
		&model.MCPServiceToken{}, &model.LLMSession{}, &model.LLMModel{},
	))
	require.NoError(t, aistore.Initialize(database, storage.DefaultBroker()))
	t.Cleanup(aistore.Disable)
	InstallArtifactModule(t, "ai")

	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	_, readToken, err := internalmcp.CreateServiceToken(
		"ai-reader", []string{model.APITokenScopeRead}, nil, currentUser.ID,
	)
	require.NoError(t, err)
	_, writeToken, err := internalmcp.CreateServiceToken(
		"ai-writer", []string{model.APITokenScopeWrite}, nil, currentUser.ID,
	)
	require.NoError(t, err)
	_, mcpToken, err := internalmcp.CreateServiceToken(
		"ai-mcp-reader", []string{model.MCPTokenScopeRead}, nil, currentUser.ID,
	)
	require.NoError(t, err)
	return &aiTestEnvironment{
		user: currentUser, token: payload.Token, readToken: readToken,
		writeToken: writeToken, mcpToken: mcpToken, confDir: confDir,
	}
}

// setupAISettingsFile points the settings package at a fresh app.ini so the
// configuration provider can persist the values it writes.
func setupAISettingsFile(t *testing.T) {
	t.Helper()
	previousConfPath := cSettings.ConfPath
	previousOpenAI := *settings.OpenAISettings
	t.Cleanup(func() {
		cSettings.ConfPath = previousConfPath
		*settings.OpenAISettings = previousOpenAI
	})
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[app]\n[server]\nPort = 9000\n"), 0o644))
	settings.Init(confPath)
	cSettings.ConfPath = confPath
}

// aiRequest re-initializes the router for every call, like the notify matrix
// does, so an asynchronous audit callback cannot retain a pooled Gin context.
func aiRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

func aiJSON(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload), response.Body.String())
	return payload
}

// mockOpenAI is a minimal OpenAI-compatible provider for the model list, title
// and code completion calls of the artifact.
type mockOpenAI struct {
	server  *httptest.Server
	mu      sync.Mutex
	title   string
	answer  string
	models  []string
	stream  []string
	waitCtx chan struct{}
}

func newMockOpenAI(t *testing.T) *mockOpenAI {
	t.Helper()
	mock := &mockOpenAI{
		title: "Nginx TLS setup", answer: "listen 80;",
		models: []string{"whisper-1", "gpt-5"},
	}
	mock.server = httptest.NewServer(http.HandlerFunc(mock.handle))
	t.Cleanup(mock.server.Close)
	return mock
}

func (m *mockOpenAI) baseURL() string { return m.server.URL + "/v1" }

func (m *mockOpenAI) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/models"):
		w.Header().Set("Content-Type", "application/json")
		entries := make([]string, 0, len(m.models))
		for _, id := range m.models {
			entries = append(entries, fmt.Sprintf(`{"id":%q,"owned_by":"openai"}`, id))
		}
		fmt.Fprintf(w, `{"object":"list","data":[%s]}`, strings.Join(entries, ","))
	case strings.HasSuffix(r.URL.Path, "/chat/completions"):
		var body struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Stream {
			m.handleStream(w)
			return
		}
		answer := m.answer
		for _, message := range body.Messages {
			if strings.Contains(message.Content, "Generate a title") {
				answer = m.title
				break
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"1","object":"chat.completion","created":0,"model":"test-model",
			"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`, answer)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockOpenAI) handleStream(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flush := w.(http.Flusher)
	for _, chunk := range m.stream {
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		flush.Flush()
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flush.Flush()
	if m.waitCtx != nil {
		<-m.waitCtx
	}
}

// useMockProvider points the saved AI configuration at the mock provider.
func (e *aiTestEnvironment) useMockProvider(t *testing.T, mock *mockOpenAI, mutate func(*settings.OpenAI)) {
	t.Helper()
	settings.OpenAISettings.Provider = settings.OpenAIProviderCustom
	settings.OpenAISettings.BaseUrl = mock.baseURL()
	settings.OpenAISettings.Proxy = ""
	settings.OpenAISettings.APIType = "OPEN_AI"
	settings.OpenAISettings.Model = "test-model"
	settings.OpenAISettings.Token = "test-token"
	settings.OpenAISettings.EnableCodeCompletion = false
	settings.OpenAISettings.CodeCompletionModel = ""
	if mutate != nil {
		mutate(settings.OpenAISettings)
	}
}

// TestAIModuleIsListedAsAnExternalModule checks that the Plugin Host registry
// reports the AI artifact instead of a builtin.
func TestAIModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupAIExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "ai", module.Manifest().Name, "ai is still compiled into the core")
	}
	response := aiRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name         string   `json:"name"`
				Builtin      bool     `json:"builtin"`
				Permissions  []string `json:"permissions"`
				Capabilities []string `json:"capabilities"`
			} `json:"manifest"`
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	found := false
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "ai" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "ai is still compiled into the core")
		require.True(t, plugin.Enabled)
		require.Contains(t, plugin.Manifest.Permissions, "websocket")
		require.Contains(t, plugin.Manifest.Permissions, "database")
		require.Contains(t, plugin.Manifest.Permissions, "secrets")
		require.Contains(t, plugin.Manifest.Capabilities, "store:ai/sessions")
		require.Contains(t, plugin.Manifest.Capabilities, "store:ai/config")
	}
	require.True(t, found, "the ai artifact is not registered")
}

// TestAISessionRoutesThroughArtifact covers authentication, session CRUD, the
// duplicate endpoint and the legacy path endpoints.
func TestAISessionRoutesThroughArtifact(t *testing.T) {
	env := setupAIExternalization(t)
	confFile := filepath.Join(env.confDir, "nginx.conf")

	created := aiRequest(t, http.MethodPost, "/api/llm_sessions",
		[]byte(fmt.Sprintf(`{"title":"Hello","path":%q}`, confFile)), env.token)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	createdPayload := aiJSON(t, created)
	require.NotZero(t, createdPayload["id"])
	require.Equal(t, confFile, createdPayload["path"])
	sessionID, ok := createdPayload["session_id"].(string)
	require.True(t, ok)
	require.NotEmpty(t, sessionID)

	list := aiRequest(t, http.MethodGet, "/api/llm_sessions", nil, env.token)
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	var sessions []map[string]any
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &sessions))
	require.Len(t, sessions, 1)
	require.Equal(t, sessionID, sessions[0]["session_id"])

	// The type filter keeps the builtin semantics.
	terminal := aiRequest(t, http.MethodPost, "/api/llm_sessions",
		[]byte(`{"title":"Terminal","type":"terminal"}`), env.token)
	require.Equal(t, http.StatusOK, terminal.Code, terminal.Body.String())
	filtered := aiRequest(t, http.MethodGet, "/api/llm_sessions?type=terminal", nil, env.token)
	require.Len(t, decodeAIList(t, filtered), 1)
	filtered = aiRequest(t, http.MethodGet, "/api/llm_sessions?type=nginx", nil, env.token)
	require.Len(t, decodeAIList(t, filtered), 1)

	updated := aiRequest(t, http.MethodPut, "/api/llm_sessions/"+sessionID,
		[]byte(`{"title":"Renamed","messages":[{"role":"user","content":"hi"}]}`), env.token)
	require.Equal(t, http.StatusOK, updated.Code, updated.Body.String())
	updatedPayload := aiJSON(t, updated)
	require.Equal(t, "Renamed", updatedPayload["title"])
	require.Equal(t, float64(1), updatedPayload["message_count"])

	duplicated := aiRequest(t, http.MethodPost, "/api/llm_sessions/"+sessionID+"/duplicate", nil, env.token)
	require.Equal(t, http.StatusOK, duplicated.Code, duplicated.Body.String())
	require.Equal(t, "Renamed (Copy)", aiJSON(t, duplicated)["title"])

	byPath := aiRequest(t, http.MethodGet, "/api/llm_messages?path="+confFile, nil, env.token)
	require.Equal(t, http.StatusOK, byPath.Code, byPath.Body.String())
	require.Equal(t, confFile, aiJSON(t, byPath)["name"])
	upsert := aiRequest(t, http.MethodPost, "/api/llm_messages",
		[]byte(fmt.Sprintf(`{"file_name":%q,"messages":[{"role":"user","content":"stored"}]}`, confFile)), env.token)
	require.Equal(t, http.StatusOK, upsert.Code, upsert.Body.String())
	require.JSONEq(t, `{"message":"ok"}`, upsert.Body.String())

	// A path outside the nginx configuration directory is rejected.
	rejected := aiRequest(t, http.MethodPost, "/api/llm_sessions",
		[]byte(`{"title":"x","path":"/etc/passwd"}`), env.token)
	require.Equal(t, http.StatusForbidden, rejected.Code, rejected.Body.String())

	deleted := aiRequest(t, http.MethodDelete, "/api/llm_sessions/"+sessionID, nil, env.token)
	require.Equal(t, http.StatusOK, deleted.Code, deleted.Body.String())
	require.JSONEq(t, `{"message":"Session deleted successfully"}`, deleted.Body.String())

	// Unauthenticated and invalid-token callers are still rejected.
	for _, token := range []string{"", "not-a-valid-credential"} {
		response := aiRequest(t, http.MethodGet, "/api/llm_sessions", nil, token)
		require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
		require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
	}
	// A read-only service token may read but not write.
	response := aiRequest(t, http.MethodGet, "/api/llm_sessions", nil, env.readToken)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	response = aiRequest(t, http.MethodPost, "/api/llm_sessions",
		[]byte(`{"title":"read-only"}`), env.readToken)
	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

func decodeAIList(t *testing.T, response *httptest.ResponseRecorder) []map[string]any {
	t.Helper()
	var sessions []map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &sessions), response.Body.String())
	return sessions
}

// TestAIConfigurationRoutesThroughArtifact covers chat models GET/PUT with
// their guards, the provider model list and title generation.
func TestAIConfigurationRoutesThroughArtifact(t *testing.T) {
	env := setupAIExternalization(t)
	mock := newMockOpenAI(t)
	env.useMockProvider(t, mock, nil)
	require.NoError(t, model.UseDB().Create(&model.LLMModel{
		Name: "test-model", ThinkingPreset: "none",
	}).Error)

	chatModels := aiRequest(t, http.MethodGet, "/api/llm/chat_models", nil, env.token)
	require.Equal(t, http.StatusOK, chatModels.Code, chatModels.Body.String())
	require.Equal(t, "test-model", aiJSON(t, chatModels)["default_model"])

	saved := aiRequest(t, http.MethodPut, "/api/llm/chat_models",
		[]byte(`{"models":[{"name":"first","thinking_preset":"none"},{"name":"second","thinking_preset":"openai","thinking_params":{"high":{"reasoning_effort":"high"}}}]}`),
		env.token)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())
	require.Len(t, aiJSON(t, saved)["models"], 2)

	// The step-up gate the builtin PUT route had is preserved.
	twoFactor := &model.User{
		Model: model.Model{ID: 201}, Name: "ai-two-factor", Status: true, OTPSecret: []byte("enabled"),
	}
	require.NoError(t, model.UseDB().Create(twoFactor).Error)
	twoFactorPayload, err := internaluser.GenerateJWT(twoFactor)
	require.NoError(t, err)
	guarded := aiRequest(t, http.MethodPut, "/api/llm/chat_models",
		[]byte(`{"models":[]}`), twoFactorPayload.Token)
	require.Equal(t, http.StatusUnauthorized, guarded.Code, guarded.Body.String())
	secureSessionID := internaluser.SetSecureSessionID(twoFactor.ID)
	request := httptest.NewRequest(http.MethodPut, "/api/llm/chat_models",
		bytes.NewBufferString(`{"models":[]}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+twoFactorPayload.Token)
	request.Header.Set("X-Secure-Session-ID", secureSessionID)
	cosyRouter.Init()
	InitRouter()
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	// The model list uses the values on the settings form.
	models := aiRequest(t, http.MethodPost, "/api/llm/models",
		[]byte(fmt.Sprintf(`{"provider":"custom","base_url":%q,"api_type":"OPEN_AI","token":"typed-token"}`, mock.baseURL())),
		env.token)
	require.Equal(t, http.StatusOK, models.Code, models.Body.String())
	modelList := aiJSON(t, models)["models"].([]any)
	require.Len(t, modelList, 2)
	require.Equal(t, "gpt-5", modelList[0].(map[string]any)["id"])

	title := aiRequest(t, http.MethodPost, "/api/generate_title",
		[]byte(`{"messages":[{"role":"user","content":"How do I configure TLS?"}]}`), env.token)
	require.Equal(t, http.StatusOK, title.Code, title.Body.String())
	require.Equal(t, "Nginx TLS setup", aiJSON(t, title)["title"])

	// The code completion flag comes from the same configuration record.
	settings.OpenAISettings.EnableCodeCompletion = true
	enabled := aiRequest(t, http.MethodGet, "/api/code_completion/enabled", nil, env.token)
	require.Equal(t, http.StatusOK, enabled.Code, enabled.Body.String())
	require.JSONEq(t, `{"enabled":true}`, enabled.Body.String())
}

// TestLLMCompletionStreamsThroughArtifact reads the SSE response of the
// artifact over a real HTTP server, so a buffered implementation would only
// deliver the frames at the end instead of as they arrive.
func TestLLMCompletionStreamsThroughArtifact(t *testing.T) {
	env := setupAIExternalization(t)
	mock := newMockOpenAI(t)
	mock.stream = []string{
		`{"choices":[{"delta":{"reasoning_content":"Let me think"}}]}`,
		`{"choices":[{"delta":{"content":"Hello "}}]}`,
		`{"choices":[{"delta":{"content":"world"}}]}`,
	}
	env.useMockProvider(t, mock, nil)

	server := httptest.NewServer(func() http.Handler {
		cosyRouter.Init()
		InitRouter()
		return cosyRouter.GetEngine()
	}())
	t.Cleanup(server.Close)

	request, err := http.NewRequest(http.MethodPost, server.URL+"/api/llm",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+env.token)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Contains(t, response.Header.Get("Content-Type"), "text/event-stream")

	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	frames := parseSSEFrames(t, string(body))
	require.Contains(t, frames, "Let me think")
	require.Contains(t, frames, "Hello world")
	require.NotContains(t, string(body), `"type":"error"`)
}

// TestLLMCompletionCancelsTheProviderOnDisconnect cancels the HTTP request
// after the first frame. The artifact process is bound to the request context,
// so its upstream provider call must be cancelled instead of running on.
func TestLLMCompletionCancelsTheProviderOnDisconnect(t *testing.T) {
	env := setupAIExternalization(t)
	cancelled := make(chan struct{})
	mock := &mockOpenAI{
		stream:  []string{`{"choices":[{"delta":{"content":"first"}}]}`},
		waitCtx: make(chan struct{}),
	}
	defer close(mock.waitCtx)
	mock.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(mock.server.Close)
	env.useMockProvider(t, mock, nil)

	server := httptest.NewServer(func() http.Handler {
		cosyRouter.Init()
		InitRouter()
		return cosyRouter.GetEngine()
	}())
	t.Cleanup(server.Close)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/api/llm",
		strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+env.token)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)
	reader := bufio.NewReader(response.Body)
	_, err = reader.ReadString('\n')
	require.NoError(t, err)
	cancel()
	_ = response.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the provider call was not cancelled after the client disconnected")
	}
}

func parseSSEFrames(t *testing.T, body string) string {
	t.Helper()
	var content strings.Builder
	for _, block := range strings.Split(body, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		event := ""
		data := ""
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimPrefix(line, "event:")
			case strings.HasPrefix(line, "data:"):
				data = strings.TrimPrefix(line, "data:")
			}
		}
		require.Equal(t, "message", event, "unexpected SSE event %q", event)
		var payload struct {
			Content string `json:"content"`
			Type    string `json:"type"`
		}
		require.NoError(t, json.Unmarshal([]byte(data), &payload), data)
		content.WriteString(payload.Content)
	}
	return content.String()
}

// TestCodeCompletionWebSocketThroughArtifact exercises the local WebSocket
// gateway: the core upgrades, pipes frames to the artifact and relays the
// completion back.
func TestCodeCompletionWebSocketThroughArtifact(t *testing.T) {
	env := setupAIExternalization(t)
	mock := newMockOpenAI(t)
	mock.answer = "listen 80;"
	env.useMockProvider(t, mock, func(saved *settings.OpenAI) {
		saved.EnableCodeCompletion = true
	})

	server := httptest.NewServer(func() http.Handler {
		cosyRouter.Init()
		InitRouter()
		return cosyRouter.GetEngine()
	}())
	t.Cleanup(server.Close)

	token := base64.RawURLEncoding.EncodeToString([]byte(env.token))
	dialer := websocket.DefaultDialer
	// A browser sends an Origin header; the gateway's CSWSH guard rejects a
	// handshake without a same-origin value.
	conn, _, err := dialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http")+"/api/code_completion?token="+token,
		http.Header{"Origin": {server.URL}},
	)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.WriteJSON(map[string]any{
		"request_id": "r1", "code": "server {", "language": "nginx",
		"position": map[string]int{"row": 1, "column": 1}, "current_indent": "  ",
	}))
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var completion map[string]any
	require.NoError(t, conn.ReadJSON(&completion))
	require.Equal(t, "r1", completion["request_id"])
	require.Equal(t, "listen 80;", completion["code"])
}

// TestMCPRoutesStayInTheCore proves the MCP transport and service-token
// management were not moved into the artifact.
func TestMCPRoutesStayInTheCore(t *testing.T) {
	env := setupAIExternalization(t)

	anonymous := aiRequest(t, http.MethodPost, "/mcp",
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`), "")
	require.Equal(t, http.StatusForbidden, anonymous.Code, anonymous.Body.String())

	request := httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"ai-matrix","version":"1.0.0"}}}`))
	request.Header.Set("Authorization", "Bearer "+env.mcpToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	cosyRouter.Init()
	InitRouter()
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NotEmpty(t, response.Header().Get("Mcp-Session-Id"))

	// Service-token management stays core-owned too: a browser user lists
	// tokens, a service token is rejected by the interactive-user gate.
	list := aiRequest(t, http.MethodGet, "/api/service_tokens", nil, env.token)
	require.Equal(t, http.StatusOK, list.Code, list.Body.String())
	rejected := aiRequest(t, http.MethodGet, "/api/service_tokens", nil, env.writeToken)
	require.Equal(t, http.StatusForbidden, rejected.Code, rejected.Body.String())

	// Revocation still applies to the MCP transport: a token revoked through
	// the management route is rejected on the next MCP call.
	record, revokedToken, err := internalmcp.CreateServiceToken(
		"ai-revoked", []string{model.MCPTokenScopeRead}, nil, env.user.ID,
	)
	require.NoError(t, err)
	revoked := aiRequest(t, http.MethodDelete, "/api/service_tokens/"+record.PublicID, nil, env.token)
	require.Equal(t, http.StatusNoContent, revoked.Code, revoked.Body.String())
	request = httptest.NewRequest(http.MethodPost, "/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"ping"}`))
	request.Header.Set("Authorization", "Bearer "+revokedToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("MCP-Protocol-Version", "2025-03-26")
	cosyRouter.Init()
	InitRouter()
	response = httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

// TestAIModuleLifecycle covers disable, enable, remove, purge and reinstall.
// A missing artifact is a 404, not a fallback to a compiled handler.
func TestAIModuleLifecycle(t *testing.T) {
	env := setupAIExternalization(t)
	status := func() int {
		return aiRequest(t, http.MethodGet, "/api/code_completion/enabled", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, status())

	response := aiRequest(t, http.MethodPost, "/api/plugins/ai/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())

	response = aiRequest(t, http.MethodPost, "/api/plugins/ai/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, status())

	response = aiRequest(t, http.MethodDelete, "/api/plugins/ai", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())
	require.Equal(t, http.StatusNotFound,
		aiRequest(t, http.MethodGet, "/api/llm_sessions", nil, env.token).Code)

	InstallArtifactModule(t, "ai")
	require.Equal(t, http.StatusOK, status())

	response = aiRequest(t, http.MethodDelete, "/api/plugins/ai?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, status())

	InstallArtifactModule(t, "ai")
	require.Equal(t, http.StatusOK, status())
}

// TestRemovingAIDoesNotAffectUnrelatedAuthentication proves the artifact is
// not part of the authentication path.
func TestRemovingAIDoesNotAffectUnrelatedAuthentication(t *testing.T) {
	env := setupAIExternalization(t)
	UninstallArtifactModule(t, "ai")

	require.Equal(t, http.StatusOK,
		aiRequest(t, http.MethodGet, "/api/settings", nil, env.token).Code)
	require.Equal(t, http.StatusOK,
		aiRequest(t, http.MethodGet, "/api/users", nil, env.token).Code)
	anonymous := aiRequest(t, http.MethodGet, "/api/settings", nil, "")
	require.Equal(t, http.StatusForbidden, anonymous.Code)
}
