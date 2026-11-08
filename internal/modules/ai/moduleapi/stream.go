package moduleapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/modules/ai/llmclient"
	"github.com/sashabaranov/go-openai"
)

// SSEHeaders is the header set of a streaming chat response. It mirrors
// api.SetSSEHeaders in the core.
func SSEHeaders() map[string]string {
	return map[string]string{
		"Content-Type":      SSEContentType,
		"Cache-Control":     "no-cache",
		"Connection":        "keep-alive",
		"X-Accel-Buffering": "no",
	}
}

// sseFrame renders one server-sent event exactly like gin's SSEvent does.
func sseFrame(event string, payload any) []byte {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	return []byte("event:" + event + "\ndata:" + string(data) + "\n\n")
}

// chatRequest is the payload of POST /api/llm.
type chatRequest struct {
	Type        string                         `json:"type"`
	Messages    []openai.ChatCompletionMessage `json:"messages"`
	Language    string                         `json:"language,omitempty"`
	NginxConfig string                         `json:"nginx_config,omitempty"`
	OSInfo      string                         `json:"os_info,omitempty"`
	Model       string                         `json:"model,omitempty"`
	Thinking    string                         `json:"thinking,omitempty"`
}

// StreamChat handles POST /api/llm. handled is false when params address
// another endpoint. Before the stream starts, a malformed body is answered with
// a response, exactly like the builtin handler; afterwards the caller writes
// the frames to an SSE response and cancels ctx when the client disconnects.
func (s *Server) StreamChat(ctx context.Context, params Params) (resp *Response, frames <-chan []byte, handled bool) {
	if strings.ToUpper(params.Method) != http.MethodPost ||
		strings.TrimSuffix(params.Path, "/") != "/api/llm" {
		return nil, nil, false
	}
	var payload chatRequest
	if bindErr := bindJSON(params.Body, &payload); bindErr != nil {
		return bindErr, nil, true
	}
	data, secrets, _, err := s.readConfig(ctx)
	if err != nil {
		response := storageErrorResponse(err)
		return &response, nil, true
	}
	messages := buildChatMessages(payload)
	cfg := llmConfig(data, secrets)

	output := make(chan []byte, 32)
	go func() {
		defer close(output)
		emit := func(event llmclient.StreamEvent) {
			frame := sseFrame("message", map[string]any{
				"type": event.Kind, "content": event.Text,
			})
			if frame == nil {
				return
			}
			select {
			case output <- frame:
			case <-ctx.Done():
			}
		}
		step, streamErr := llmclient.StreamChat(ctx, cfg, payload.Model, payload.Thinking, messages, emit)
		if streamErr != nil {
			sendStreamError(ctx, output, streamErr)
			return
		}
		for step(discardWriter{}) {
			if ctx.Err() != nil {
				return
			}
		}
	}()
	return nil, output, true
}

// buildChatMessages builds the system prompt and the user messages exactly as
// the builtin handler does.
func buildChatMessages(payload chatRequest) []openai.ChatCompletionMessage {
	systemPrompt := llmclient.NginxConfigPrompt
	if payload.Type == "terminal" {
		systemPrompt = llmclient.TerminalAssistantPrompt
		if payload.OSInfo != "" {
			systemPrompt += fmt.Sprintf("\n\nSystem Information: %s", payload.OSInfo)
		}
	}
	if payload.Language != "" {
		systemPrompt += fmt.Sprintf("\n\nIMPORTANT: Please respond in the language corresponding to this language code: %s", payload.Language)
	}
	messages := []openai.ChatCompletionMessage{
		{Role: openai.ChatMessageRoleSystem, Content: systemPrompt},
	}
	if payload.Type != "terminal" && payload.NginxConfig != "" {
		if len(payload.Messages) > 0 && payload.Messages[0].Role == openai.ChatMessageRoleUser {
			payload.Messages[0].Content = fmt.Sprintf(
				"Nginx Configuration:\n```nginx\n%s\n```\n\n%s",
				payload.NginxConfig, payload.Messages[0].Content,
			)
		}
	}
	// Earlier reasoning is shown in the chat but not sent back: providers such
	// as DeepSeek reject assistant messages that carry it.
	for i := range payload.Messages {
		payload.Messages[i].ReasoningContent = ""
	}
	return append(messages, payload.Messages...)
}

func sendStreamError(ctx context.Context, output chan<- []byte, err error) {
	frame := sseFrame("message", map[string]any{
		"type": llmclient.StreamEventError, "content": err.Error(),
	})
	if frame == nil {
		return
	}
	select {
	case output <- frame:
	case <-ctx.Done():
	}
}

// discardWriter is the sink of the relay step; the frames reach the caller
// through emit, not through the writer.
type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
