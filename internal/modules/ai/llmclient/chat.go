package llmclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sashabaranov/go-openai"
)

// System prompts of the assistant. They mirror internal/llm/prompts.go, which
// stays the core copy.
const (
	NginxConfigPrompt = `You are a assistant who can help users write and optimise the configurations of Nginx,
the first user message contains the content of the configuration file which is currently opened by the user and
the current language code(CLC). You suppose to use the language corresponding to the CLC to give the first reply.
Later the language environment depends on the user message.
The first reply should involve the key information of the file and ask user what can you help them.`

	TerminalAssistantPrompt = `You are a terminal assistant for Linux/Unix systems. You help users with:

1. Command line operations and troubleshooting
2. System administration tasks  
3. Shell scripting and automation
4. File system operations and permissions
5. Process management and system monitoring
6. Network configuration and debugging
7. Package management (apt, yum, dnf, etc.)
8. Service management (systemctl, systemd)

The user message may contain system information and current terminal context. 
Provide helpful, accurate commands and explanations specific to your system.
Always prioritize safety and explain potentially dangerous operations.
Use the user's preferred language for communication.`
)

// ChatRequestOptions resolves the model and the extra request body of a chat.
// An empty model means the default model; an empty level leaves the provider's
// own default in place.
func ChatRequestOptions(cfg Config, modelName, level string) (string, map[string]any, error) {
	if modelName == "" {
		modelName = cfg.Model
	}
	index := slices.IndexFunc(cfg.ChatModels, func(m ChatModel) bool { return m.Name == modelName })
	if index < 0 {
		if modelName == cfg.Model && level == "" {
			return modelName, nil, nil
		}
		return "", nil, newError(40201, "Model {0} is not enabled for the assistant", modelName)
	}
	if level == "" {
		return modelName, nil, nil
	}
	extra, ok := cfg.ChatModels[index].ThinkingParams[level]
	if !ok {
		return "", nil, newError(40202, "Thinking level {0} is not configured for model {1}", level, modelName)
	}
	return modelName, extra, nil
}

// Event kinds relayed to the chat panel.
const (
	StreamEventMessage   = "message"
	StreamEventReasoning = "reasoning"
	StreamEventError     = "error"
)

// streamFlushInterval batches the provider's small deltas into fewer events.
const streamFlushInterval = 500 * time.Millisecond

// StreamEvent is one event relayed to the chat panel.
type StreamEvent struct {
	Kind string
	Text string
}

// rawChatStream is the part of the go-openai chat stream the relay reads.
type rawChatStream interface {
	RecvRaw() ([]byte, error)
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
		} `json:"delta"`
	} `json:"choices"`
}

func parseStreamChunk(raw []byte) (content, reasoning string, err error) {
	var chunk streamChunk
	if err = json.Unmarshal(raw, &chunk); err != nil {
		return "", "", err
	}
	if len(chunk.Choices) == 0 {
		return "", "", nil
	}
	delta := chunk.Choices[0].Delta
	reasoning = delta.ReasoningContent
	if reasoning == "" {
		reasoning = delta.Reasoning
	}
	return delta.Content, reasoning, nil
}

// RelayChatStream reads the provider stream and returns a step function that
// emits the reasoning and answer in batches, each kind in its own event,
// followed by an error event if the stream fails. The step function returns
// false after the final event, which is the contract of gin's Context.Stream
// and of moduleapi's stream server.
func RelayChatStream(stream rawChatStream, emit func(StreamEvent)) func(io.Writer) bool {
	events := make(chan StreamEvent)
	go func() {
		defer close(events)
		deltas := make(chan StreamEvent)
		go func() {
			defer close(deltas)
			for {
				raw, err := stream.RecvRaw()
				if errors.Is(err, io.EOF) {
					return
				}
				if err != nil {
					deltas <- StreamEvent{Kind: StreamEventError, Text: err.Error()}
					return
				}
				content, reasoning, err := parseStreamChunk(raw)
				if err != nil {
					continue
				}
				if reasoning != "" {
					deltas <- StreamEvent{Kind: StreamEventReasoning, Text: reasoning}
				}
				if content != "" {
					deltas <- StreamEvent{Kind: StreamEventMessage, Text: content}
				}
			}
		}()

		ticker := time.NewTicker(streamFlushInterval)
		defer ticker.Stop()
		var reasoning, content strings.Builder
		flush := func() {
			if reasoning.Len() > 0 {
				events <- StreamEvent{Kind: StreamEventReasoning, Text: reasoning.String()}
				reasoning.Reset()
			}
			if content.Len() > 0 {
				events <- StreamEvent{Kind: StreamEventMessage, Text: content.String()}
				content.Reset()
			}
		}
		for {
			select {
			case delta, ok := <-deltas:
				if !ok {
					flush()
					return
				}
				switch delta.Kind {
				case StreamEventError:
					flush()
					events <- delta
					return
				case StreamEventReasoning:
					reasoning.WriteString(delta.Text)
				default:
					content.WriteString(delta.Text)
				}
			case <-ticker.C:
				flush()
			}
		}
	}()

	return func(io.Writer) bool {
		event, ok := <-events
		if !ok {
			return false
		}
		emit(event)
		return event.Kind != StreamEventError
	}
}

// StreamChat starts one streaming chat completion and returns the relay step
// function. The caller drives it and stops when it returns false. ctx is the
// cancellation of the provider call: when the client disconnects the caller
// cancels ctx and the provider request is aborted.
func StreamChat(
	ctx context.Context, cfg Config, modelName, level string,
	messages []openai.ChatCompletionMessage, emit func(StreamEvent),
) (func(io.Writer) bool, error) {
	modelName, extraBody, err := ChatRequestOptions(cfg, modelName, level)
	if err != nil {
		return nil, err
	}
	client, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	requestCtx := WithExtraBody(ctx, extraBody)
	stream, err := client.CreateChatCompletionStream(requestCtx, openai.ChatCompletionRequest{
		Model: modelName, Messages: messages, Stream: true,
	})
	if err != nil {
		return nil, err
	}
	step := RelayChatStream(stream, emit)
	// The relay owns the stream lifetime; close it when the caller stops.
	return func(w io.Writer) bool {
		next := step(w)
		if !next {
			_ = stream.Close()
		}
		return next
	}, nil
}
