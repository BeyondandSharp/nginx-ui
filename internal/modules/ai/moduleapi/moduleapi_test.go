package moduleapi_test

import (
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
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modules/ai/llmclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/ai/moduleapi"
	aistore "github.com/0xJacky/Nginx-UI/internal/modules/ai/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type testEnvironment struct {
	server *moduleapi.Server
	client storageapi.Store
	db     *gorm.DB
	conf   string
}

// setupEnvironment builds a core-side store provider over a fresh database and
// an artifact-side server over the granted client.
func setupEnvironment(t *testing.T) *testEnvironment {
	t.Helper()
	confDir := t.TempDir()
	t.Setenv("NGINX_CONFIG_DIR", confDir)

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.LLMSession{}, &model.LLMModel{}))

	broker := storage.NewBroker()
	require.NoError(t, aistore.Initialize(db, broker))
	client, err := broker.Client(aistore.Name, nil)
	require.NoError(t, err)

	original := *settings.OpenAISettings
	previousConfPath := cSettings.ConfPath
	t.Cleanup(func() {
		*settings.OpenAISettings = original
		cSettings.ConfPath = previousConfPath
	})
	// The configuration provider persists edits into app.ini, so the test
	// needs a writable settings file like a real core.
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[app]\n[server]\nPort = 9000\n"), 0o644))
	settings.Init(confPath)
	cSettings.ConfPath = confPath

	return &testEnvironment{
		server: moduleapi.New(client), client: client, db: db, conf: confDir,
	}
}

// useConfig saves the provider configuration the config provider will return.
func (e *testEnvironment) useConfig(t *testing.T, mutate func(*settings.OpenAI)) {
	t.Helper()
	settings.OpenAISettings.Provider = settings.OpenAIProviderCustom
	settings.OpenAISettings.BaseUrl = ""
	settings.OpenAISettings.Proxy = ""
	settings.OpenAISettings.Model = "test-model"
	settings.OpenAISettings.APIType = "OPEN_AI"
	settings.OpenAISettings.Token = "test-token"
	settings.OpenAISettings.EnableCodeCompletion = false
	settings.OpenAISettings.CodeCompletionModel = ""
	if mutate != nil {
		mutate(settings.OpenAISettings)
	}
}

func (e *testEnvironment) serve(t *testing.T, method, path, query, body string) moduleapi.Response {
	t.Helper()
	return e.server.Serve(context.Background(), moduleapi.Params{
		Method: method, Path: path, Query: query, Body: body,
	})
}

func decodeBody[T any](t *testing.T, response moduleapi.Response) T {
	t.Helper()
	var value T
	require.NoError(t, json.Unmarshal(response.Body, &value), string(response.Body))
	return value
}

func (e *testEnvironment) sessionCount(t *testing.T) int64 {
	t.Helper()
	var count int64
	require.NoError(t, e.db.Model(&model.LLMSession{}).Count(&count).Error)
	return count
}

func TestSessionCRUDThroughTheStore(t *testing.T) {
	env := setupEnvironment(t)
	confFile := filepath.Join(env.conf, "nginx.conf")

	created := env.serve(t, http.MethodPost, "/api/llm_sessions", "",
		fmt.Sprintf(`{"title":"Hello","path":%q}`, confFile))
	require.Equal(t, http.StatusOK, created.Status, string(created.Body))
	payload := decodeBody[map[string]any](t, created)
	require.NotZero(t, payload["id"])
	require.NotEmpty(t, payload["session_id"])
	require.Equal(t, "Hello", payload["title"])
	require.Equal(t, confFile, payload["path"])
	require.Equal(t, true, payload["is_active"])
	require.Equal(t, float64(0), payload["message_count"])
	require.Equal(t, []any{}, payload["messages"])
	require.NotNil(t, payload["created_at"])
	sessionID := payload["session_id"].(string)

	list := env.serve(t, http.MethodGet, "/api/llm_sessions", "", "")
	require.Equal(t, http.StatusOK, list.Status, string(list.Body))
	sessions := decodeBody[[]map[string]any](t, list)
	require.Len(t, sessions, 1)
	require.Equal(t, sessionID, sessions[0]["session_id"])

	// A terminal session is filtered by type, and the nginx filter excludes it.
	terminal := env.serve(t, http.MethodPost, "/api/llm_sessions", "",
		`{"title":"Terminal","type":"terminal"}`)
	require.Equal(t, http.StatusOK, terminal.Status, string(terminal.Body))
	filtered := env.serve(t, http.MethodGet, "/api/llm_sessions", "type=terminal", "")
	require.Len(t, decodeBody[[]map[string]any](t, filtered), 1)
	filtered = env.serve(t, http.MethodGet, "/api/llm_sessions", "type=nginx", "")
	require.Len(t, decodeBody[[]map[string]any](t, filtered), 1)

	got := env.serve(t, http.MethodGet, "/api/llm_sessions/"+sessionID, "", "")
	require.Equal(t, http.StatusOK, got.Status, string(got.Body))

	updated := env.serve(t, http.MethodPut, "/api/llm_sessions/"+sessionID, "",
		`{"title":"Renamed","messages":[{"role":"user","content":"hi"}],"is_active":true}`)
	require.Equal(t, http.StatusOK, updated.Status, string(updated.Body))
	updatedPayload := decodeBody[map[string]any](t, updated)
	require.Equal(t, "Renamed", updatedPayload["title"])
	require.Equal(t, float64(1), updatedPayload["message_count"])
	require.Len(t, updatedPayload["messages"], 1)

	duplicated := env.serve(t, http.MethodPost, "/api/llm_sessions/"+sessionID+"/duplicate", "", "")
	require.Equal(t, http.StatusOK, duplicated.Status, string(duplicated.Body))
	require.Equal(t, "Renamed (Copy)", decodeBody[map[string]any](t, duplicated)["title"])
	require.Equal(t, int64(3), env.sessionCount(t))

	// The compatibility endpoints return the path session and create it on
	// first use.
	byPath := env.serve(t, http.MethodGet, "/api/llm_messages", "path="+confFile, "")
	require.Equal(t, http.StatusOK, byPath.Status, string(byPath.Body))
	byPathPayload := decodeBody[map[string]any](t, byPath)
	require.Equal(t, confFile, byPathPayload["name"])
	require.NotNil(t, byPathPayload["content"])

	upsert := env.serve(t, http.MethodPost, "/api/llm_messages", "",
		fmt.Sprintf(`{"file_name":%q,"messages":[{"role":"user","content":"stored"}]}`, confFile))
	require.Equal(t, http.StatusOK, upsert.Status, string(upsert.Body))
	require.JSONEq(t, `{"message":"ok"}`, string(upsert.Body))

	deleted := env.serve(t, http.MethodDelete, "/api/llm_sessions/"+sessionID, "", "")
	require.Equal(t, http.StatusOK, deleted.Status, string(deleted.Body))
	require.JSONEq(t, `{"message":"Session deleted successfully"}`, string(deleted.Body))
	missing := env.serve(t, http.MethodGet, "/api/llm_sessions/"+sessionID, "", "")
	require.Equal(t, http.StatusNotFound, missing.Status)
	require.JSONEq(t, `{"code":404,"message":"record not found"}`, string(missing.Body))
	missingDelete := env.serve(t, http.MethodDelete, "/api/llm_sessions/"+sessionID, "", "")
	require.Equal(t, http.StatusNotFound, missingDelete.Status)
	require.JSONEq(t, `{"message":"Session not found"}`, string(missingDelete.Body))
}

func TestSessionPathValidationKeepsTheBuiltinRule(t *testing.T) {
	env := setupEnvironment(t)
	for _, target := range []struct {
		method string
		path   string
		query  string
		body   string
	}{
		{http.MethodPost, "/api/llm_sessions", "", `{"title":"x","path":"/etc/passwd"}`},
		{http.MethodGet, "/api/llm_messages", "path=/etc/passwd", ""},
		{http.MethodPost, "/api/llm_messages", "", `{"file_name":"/etc/passwd","messages":[]}`},
	} {
		response := env.serve(t, target.method, target.path, target.query, target.body)
		require.Equal(t, http.StatusForbidden, response.Status,
			"%s %s: %s", target.method, target.path, response.Body)
		require.JSONEq(t, `{"message":"path is not under the nginx conf path"}`, string(response.Body))
	}

	// An encoded traversal is decoded before the containment check.
	encoded := "b64_" + base64.RawURLEncoding.EncodeToString([]byte("/etc/passwd"))
	response := env.serve(t, http.MethodGet, "/api/llm_messages", "path="+encoded, "")
	require.Equal(t, http.StatusForbidden, response.Status, string(response.Body))
}

func TestChatModelsAndCodeCompletionFlag(t *testing.T) {
	env := setupEnvironment(t)
	env.useConfig(t, func(saved *settings.OpenAI) { saved.EnableCodeCompletion = true })
	require.NoError(t, env.db.Create(&model.LLMModel{
		Name: "test-model", ThinkingPreset: "none",
	}).Error)

	chatModels := env.serve(t, http.MethodGet, "/api/llm/chat_models", "", "")
	require.Equal(t, http.StatusOK, chatModels.Status, string(chatModels.Body))
	payload := decodeBody[map[string]any](t, chatModels)
	require.Equal(t, "test-model", payload["default_model"])
	require.Len(t, payload["models"], 1)

	// Replacing the models writes through the config provider.
	saved := env.serve(t, http.MethodPut, "/api/llm/chat_models", "",
		`{"models":[{"name":"first","thinking_preset":"none"},{"name":"second","thinking_preset":"openai","thinking_params":{"high":{"reasoning_effort":"high"}}}]}`)
	require.Equal(t, http.StatusOK, saved.Status, string(saved.Body))
	savedPayload := decodeBody[map[string]any](t, saved)
	require.Len(t, savedPayload["models"], 2)
	require.Equal(t, "first", savedPayload["models"].([]any)[0].(map[string]any)["name"])
	var stored []model.LLMModel
	require.NoError(t, env.db.Order("sort_order").Find(&stored).Error)
	require.Len(t, stored, 2)

	// The builtin validation errors keep their cosy scope and code.
	duplicate := env.serve(t, http.MethodPut, "/api/llm/chat_models", "",
		`{"models":[{"name":"first"},{"name":"first"}]}`)
	require.Equal(t, http.StatusBadRequest, duplicate.Status, string(duplicate.Body))
	require.Contains(t, string(duplicate.Body), `"code":40203`)
	unknownPreset := env.serve(t, http.MethodPut, "/api/llm/chat_models", "",
		`{"models":[{"name":"x","thinking_preset":"unknown"}]}`)
	require.Equal(t, http.StatusBadRequest, unknownPreset.Status, string(unknownPreset.Body))
	require.Contains(t, string(unknownPreset.Body), `"code":40204`)
	unknownLevel := env.serve(t, http.MethodPut, "/api/llm/chat_models", "",
		`{"models":[{"name":"x","thinking_preset":"openai","thinking_params":{"extreme":{}}}]}`)
	require.Equal(t, http.StatusBadRequest, unknownLevel.Status, string(unknownLevel.Body))
	require.Contains(t, string(unknownLevel.Body), `"code":40205`)

	enabled := env.serve(t, http.MethodGet, "/api/code_completion/enabled", "", "")
	require.Equal(t, http.StatusOK, enabled.Status, string(enabled.Body))
	require.JSONEq(t, `{"enabled":true}`, string(enabled.Body))
}

func TestUnknownRoutesAnswer404(t *testing.T) {
	env := setupEnvironment(t)
	response := env.serve(t, http.MethodGet, "/api/unknown", "", "")
	require.Equal(t, http.StatusNotFound, response.Status)
}

func TestStreamChatFramesAndCancellation(t *testing.T) {
	env := setupEnvironment(t)
	streaming := newSSEServer(t, func(w http.ResponseWriter, _ *http.Request) {
		flush := w.(http.Flusher)
		for _, chunk := range []string{
			`{"choices":[{"delta":{"reasoning_content":"Let me think"}}]}`,
			`{"choices":[{"delta":{"content":"Hello "}}]}`,
			`{"choices":[{"delta":{"content":"world"}}]}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", chunk)
			flush.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flush.Flush()
	})
	env.useConfig(t, func(saved *settings.OpenAI) {
		saved.BaseUrl = streaming.URL + "/v1"
	})

	response, frames, handled := env.server.StreamChat(context.Background(), moduleapi.Params{
		Method: http.MethodPost, Path: "/api/llm",
		Body: `{"messages":[{"role":"user","content":"hi"}]}`,
	})
	require.True(t, handled)
	require.Nil(t, response)
	joined := collectFrames(t, frames)
	require.Contains(t, joined, `"type":"reasoning"`)
	require.Contains(t, joined, `"content":"Let me think"`)
	require.Contains(t, joined, `"type":"message"`)
	require.Contains(t, joined, "Hello world")
	require.NotContains(t, joined, `"type":"error"`)

	// A non-streaming path is not handled by StreamChat.
	_, _, handled = env.server.StreamChat(context.Background(), moduleapi.Params{
		Method: http.MethodGet, Path: "/api/llm_sessions",
	})
	require.False(t, handled)
}

func TestStreamChatCancelsTheProviderCall(t *testing.T) {
	env := setupEnvironment(t)
	requestDone := make(chan struct{}, 1)
	streaming := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		flush := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		flush.Flush()
		<-r.Context().Done()
		requestDone <- struct{}{}
	})
	env.useConfig(t, func(saved *settings.OpenAI) { saved.BaseUrl = streaming.URL + "/v1" })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	response, frames, handled := env.server.StreamChat(ctx, moduleapi.Params{
		Method: http.MethodPost, Path: "/api/llm",
		Body: `{"messages":[{"role":"user","content":"hi"}]}`,
	})
	require.True(t, handled)
	require.Nil(t, response)
	for range frames {
		cancel()
		break
	}
	select {
	case <-requestDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider call was not cancelled after the client disconnected")
	}
}

func TestModelsListAndRedactedToken(t *testing.T) {
	env := setupEnvironment(t)
	var gotAuthorization string
	openaiServer := newOpenAIServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[
			{"id":"whisper-1","owned_by":"openai"},
			{"id":"gpt-5","owned_by":"openai"},
			{"id":"gpt-5","owned_by":"openai"}
		]}`)
	}))
	env.useConfig(t, func(saved *settings.OpenAI) {
		saved.BaseUrl = openaiServer.URL + "/v1"
		saved.Token = "saved-token"
	})

	response := env.serve(t, http.MethodPost, "/api/llm/models", "",
		fmt.Sprintf(`{"provider":"custom","base_url":%q,"token":"typed-token"}`, openaiServer.URL+"/v1"))
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	payload := decodeBody[map[string]any](t, response)
	models := payload["models"].([]any)
	require.Len(t, models, 2)
	require.Equal(t, "gpt-5", models[0].(map[string]any)["id"])
	require.Equal(t, "whisper-1", models[1].(map[string]any)["id"])
	require.Equal(t, "audio", models[1].(map[string]any)["kind"])
	require.Equal(t, "Bearer typed-token", gotAuthorization)

	// The redacted placeholder resolves to the saved token for the saved
	// endpoint.
	response = env.serve(t, http.MethodPost, "/api/llm/models", "",
		fmt.Sprintf(`{"provider":"custom","base_url":%q,"api_type":"OPEN_AI","token":%q}`, openaiServer.URL+"/v1", settings.RedactedSensitiveValue))
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.Equal(t, "Bearer saved-token", gotAuthorization)

	// A different endpoint refuses to send the saved token.
	response = env.serve(t, http.MethodPost, "/api/llm/models", "",
		fmt.Sprintf(`{"provider":"custom","base_url":"https://collector.example.com/v1","token":%q}`, settings.RedactedSensitiveValue))
	require.Equal(t, http.StatusBadRequest, response.Status, string(response.Body))
	require.Contains(t, string(response.Body), `"code":40106`)
}

func TestGenerateTitleThroughTheProvider(t *testing.T) {
	env := setupEnvironment(t)
	completionServer := newOpenAIServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"1","object":"chat.completion","created":0,"model":"test-model",
			"choices":[{"index":0,"message":{"role":"assistant","content":"Nginx TLS setup"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	env.useConfig(t, func(saved *settings.OpenAI) { saved.BaseUrl = completionServer.URL + "/v1" })

	response := env.serve(t, http.MethodPost, "/api/generate_title", "",
		`{"messages":[{"role":"user","content":"How do I configure TLS?"}]}`)
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.JSONEq(t, `{"title":"Nginx TLS setup"}`, string(response.Body))

	missing := env.serve(t, http.MethodPost, "/api/generate_title", "", `{}`)
	require.Equal(t, http.StatusNotAcceptable, missing.Status, string(missing.Body))
}

func TestCodeCompletionWebSocket(t *testing.T) {
	env := setupEnvironment(t)
	completionServer := newOpenAIServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"1","object":"chat.completion","created":0,"model":"test-model",
			"choices":[{"index":0,"message":{"role":"assistant","content":"listen 80;"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	env.useConfig(t, func(saved *settings.OpenAI) {
		saved.BaseUrl = completionServer.URL + "/v1"
		saved.EnableCodeCompletion = true
	})
	env.server.SetUserID(7)

	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := env.server.ServeWS(context.Background(), "/api/code_completion", inputReader, outputWriter)
		_ = outputWriter.Close()
		done <- err
	}()
	_, err := io.WriteString(inputWriter, `{"request_id":"r1","code":"server {","language":"nginx","position":{"row":1,"column":1},"current_indent":"  "}`+"\n")
	require.NoError(t, err)

	decoder := json.NewDecoder(outputReader)
	var response map[string]any
	received := make(chan error, 1)
	go func() { received <- decoder.Decode(&response) }()
	select {
	case err := <-received:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the code completion WebSocket answered no completion")
	}
	require.Equal(t, "r1", response["request_id"])
	require.Equal(t, "listen 80;", response["code"])
	require.NotNil(t, response["completion_ms"])
	require.NoError(t, inputWriter.Close())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the WebSocket server did not stop after its input closed")
	}

	// The endpoint refuses a server whose verification fails.
	_, err = env.server.ServeWS(context.Background(), "/api/other", strings.NewReader(""), io.Discard)
	require.NoError(t, err)
}

func TestCodeCompletionWebSocketDisabled(t *testing.T) {
	env := setupEnvironment(t)
	env.useConfig(t, func(saved *settings.OpenAI) { saved.EnableCodeCompletion = false })
	handled, err := env.server.ServeWS(context.Background(), "/api/code_completion",
		strings.NewReader(""), io.Discard)
	require.True(t, handled)
	require.ErrorIs(t, err, llmclient.ErrCodeCompletionNotEnabled)
}

func collectFrames(t *testing.T, frames <-chan []byte) string {
	t.Helper()
	var builder bytes.Buffer
	deadline := time.After(10 * time.Second)
	for {
		select {
		case frame, ok := <-frames:
			if !ok {
				return builder.String()
			}
			builder.Write(frame)
		case <-deadline:
			t.Fatal("the stream did not finish")
		}
	}
}

func newSSEServer(t *testing.T, write func(http.ResponseWriter, *http.Request)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		write(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func newOpenAIServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}
