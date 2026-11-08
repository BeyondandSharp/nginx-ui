package llmclient

import (
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseStreamChunk(t *testing.T) {
	tests := []struct {
		name          string
		raw           string
		wantContent   string
		wantReasoning string
	}{
		{
			name: "returns empty strings when choices are missing",
			raw:  `{"choices":[]}`,
		},
		{
			name:        "returns delta content from first choice",
			raw:         `{"choices":[{"delta":{"content":"atlas"}}]}`,
			wantContent: "atlas",
		},
		{
			name:          "reads reasoning_content from DeepSeek and Qwen",
			raw:           `{"choices":[{"delta":{"reasoning_content":"Let me think"}}]}`,
			wantReasoning: "Let me think",
		},
		{
			name:          "reads reasoning from Ollama",
			raw:           `{"choices":[{"delta":{"content":"","reasoning":"The user asks"}}]}`,
			wantReasoning: "The user asks",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			content, reasoning, err := parseStreamChunk([]byte(test.raw))
			require.NoError(t, err)
			assert.Equal(t, test.wantContent, content)
			assert.Equal(t, test.wantReasoning, reasoning)
		})
	}
}

type fakeChatStream struct {
	chunks []string
	err    error
}

func (s *fakeChatStream) RecvRaw() ([]byte, error) {
	if len(s.chunks) == 0 {
		if s.err != nil {
			return nil, s.err
		}
		return nil, io.EOF
	}
	chunk := s.chunks[0]
	s.chunks = s.chunks[1:]
	return []byte(chunk), nil
}

func collectStream(stream rawChatStream) []StreamEvent {
	var events []StreamEvent
	step := RelayChatStream(stream, func(event StreamEvent) {
		events = append(events, event)
	})
	for step(io.Discard) {
	}
	return events
}

func joinEvents(events []StreamEvent, kind string) string {
	var text string
	for _, event := range events {
		if event.Kind == kind {
			text += event.Text
		}
	}
	return text
}

func TestRelayChatStreamSeparatesReasoningFromTheAnswer(t *testing.T) {
	events := collectStream(&fakeChatStream{chunks: []string{
		`{"choices":[{"delta":{"reasoning_content":"1 plus 1 "}}]}`,
		`{"choices":[{"delta":{"reasoning_content":"is 2."}}]}`,
		`{"choices":[{"delta":{"content":"The answer "}}]}`,
		`{"choices":[{"delta":{"content":"is 2."}}]}`,
	}})

	assert.Equal(t, "1 plus 1 is 2.", joinEvents(events, StreamEventReasoning))
	assert.Equal(t, "The answer is 2.", joinEvents(events, StreamEventMessage))
	require.NotEmpty(t, events)
	assert.Equal(t, StreamEventReasoning, events[0].Kind, "reasoning is sent before the answer")
}

func TestRelayChatStreamEndsWithTheError(t *testing.T) {
	events := collectStream(&fakeChatStream{
		chunks: []string{`{"choices":[{"delta":{"content":"partial"}}]}`},
		err:    errors.New("connection reset"),
	})

	require.Len(t, events, 2)
	assert.Equal(t, StreamEvent{Kind: StreamEventMessage, Text: "partial"}, events[0])
	assert.Equal(t, StreamEvent{Kind: StreamEventError, Text: "connection reset"}, events[1])
}

func TestChatRequestOptions(t *testing.T) {
	cfg := Config{
		Model: "default-model",
		ChatModels: []ChatModel{
			{Name: "default-model", ThinkingPreset: "none"},
			{Name: "thinking-model", ThinkingPreset: "openai",
				ThinkingParams: map[string]map[string]any{"high": {"reasoning_effort": "high"}}},
		},
	}

	name, extra, err := ChatRequestOptions(cfg, "", "")
	require.NoError(t, err)
	assert.Equal(t, "default-model", name)
	assert.Empty(t, extra)

	name, extra, err = ChatRequestOptions(cfg, "thinking-model", "high")
	require.NoError(t, err)
	assert.Equal(t, "thinking-model", name)
	assert.Equal(t, "high", extra["reasoning_effort"])

	_, _, err = ChatRequestOptions(cfg, "missing-model", "")
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, int32(40201), apiErr.Code)

	_, _, err = ChatRequestOptions(cfg, "thinking-model", "medium")
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, int32(40202), apiErr.Code)
}

func TestCodeCompletionResponseCleaning(t *testing.T) {
	// A fenced answer is unwrapped and the already typed word is dropped.
	cleaned := cleanCompletionResponse("```nginx\nlisten 80;\n```", "server {", "")
	assert.Equal(t, "listen 80;", cleaned)

	// Indentation of a multi-line completion follows the current line.
	cleaned = cleanCompletionResponse("\n  location / {\n  proxy_pass http://x;\n  }", "", "  ")
	assert.Equal(t, "\n      location / {\n      proxy_pass http://x;\n  }", cleaned)
}
