package llmclient

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/sashabaranov/go-openai"
)

const (
	// MaxCodeCompletionTokens bounds one completion.
	MaxCodeCompletionTokens = 2000
	// CodeCompletionTemperature is the sampling temperature of a completion.
	CodeCompletionTemperature = 1
	// CodeCompletionSystemPrompt is the system prompt of a completion.
	CodeCompletionSystemPrompt = "You are a code completion assistant. " +
		"Complete the provided code snippet based on the context and instruction." +
		"[IMPORTANT] Keep the original code indentation."
)

// Position is the cursor position of a completion request.
type Position struct {
	Row    int `json:"row"`
	Column int `json:"column"`
}

// CodeCompletionRequest is one code completion request from the editor.
type CodeCompletionRequest struct {
	RequestID     string   `json:"request_id"`
	UserID        uint64   `json:"user_id"`
	Context       string   `json:"context"`
	Code          string   `json:"code"`
	Suffix        string   `json:"suffix"`
	Language      string   `json:"language"`
	Position      Position `json:"position"`
	CurrentIndent string   `json:"current_indent"`
}

var (
	completionMu      sync.Mutex
	completionCancels = make(map[uint64]context.CancelFunc)
)

// Send runs one completion. The returned completed code and error match the
// builtin implementation. The request user id keys the cancellation map, so a
// newer request from the same user cancels the older provider call.
func Send(ctx context.Context, cfg Config, c *CodeCompletionRequest) (string, error) {
	completionMu.Lock()
	if cancel, ok := completionCancels[c.UserID]; ok {
		cancel()
	}
	requestCtx, cancel := context.WithCancel(ctx)
	completionCancels[c.UserID] = cancel
	completionMu.Unlock()
	defer func() {
		cancel()
		completionMu.Lock()
		delete(completionCancels, c.UserID)
		completionMu.Unlock()
	}()

	client, err := NewClient(cfg)
	if err != nil {
		return "", err
	}
	userPrompt := "Here is a file written in " + c.Language + ":\n```\n" + c.Context + "\n```\n"
	userPrompt += "I'm editing at row " + strconv.Itoa(c.Position.Row) + ", column " + strconv.Itoa(c.Position.Column) + ".\n"
	userPrompt += "Code before cursor:\n```\n" + c.Code + "\n```\n"
	if c.Suffix != "" {
		userPrompt += "Code after cursor:\n```\n" + c.Suffix + "\n```\n"
	}
	userPrompt += "Instruction: Only provide the completed code that should be inserted at the cursor position without explanations. " +
		"The code should be syntactically correct and follow best practices for " + c.Language + ". " +
		"IMPORTANT: If the cursor is at the end of a line and the completion should start on a new line, begin with a newline character. " +
		"For multi-line completions, use proper indentation - the current line uses '" + c.CurrentIndent + "' as base indentation. " +
		"Each new line should maintain consistent indentation levels appropriate for the code structure."

	messages := []openai.ChatCompletionMessage{
		{Role: openai.ChatMessageRoleSystem, Content: CodeCompletionSystemPrompt},
		{Role: openai.ChatMessageRoleUser, Content: userPrompt},
	}
	response, err := client.CreateChatCompletion(requestCtx, openai.ChatCompletionRequest{
		Model:               cfg.CodeCompletionModelName(),
		Messages:            messages,
		MaxCompletionTokens: MaxCodeCompletionTokens,
		Temperature:         CodeCompletionTemperature,
	})
	if err != nil {
		return "", err
	}
	if len(response.Choices) == 0 {
		return "", nil
	}
	completed := response.Choices[0].Message.Content
	lastWord := extractLastWord(c.Code)
	return cleanCompletionResponse(completed, lastWord, c.CurrentIndent), nil
}

func extractLastWord(code string) string {
	if code == "" {
		return ""
	}
	return regexp.MustCompile(`[a-zA-Z0-9_]+$`).FindString(code)
}

func cleanCompletionResponse(response string, lastWord string, currentIndent string) string {
	cleanResp := regexp.MustCompile(`<think>[\s\S]*?</think>`).ReplaceAllString(response, "")

	codeBlockRegex := regexp.MustCompile("```(?:[a-zA-Z]+)?\n((?:.|\n)*?)\n```")
	matches := codeBlockRegex.FindStringSubmatch(cleanResp)
	if len(matches) > 1 {
		cleanResp = matches[1]
	} else {
		cleanResp = strings.TrimRight(cleanResp, " \t")
	}
	cleanResp = strings.Trim(cleanResp, "`")
	if lastWord != "" && strings.HasPrefix(strings.TrimLeft(cleanResp, " \t\n"), lastWord) {
		trimmed := strings.TrimLeft(cleanResp, " \t\n")
		leadingWhitespace := cleanResp[:len(cleanResp)-len(trimmed)]
		cleanResp = leadingWhitespace + trimmed[len(lastWord):]
	}
	return fixCompletionIndentation(cleanResp, currentIndent)
}

func fixCompletionIndentation(completion string, baseIndent string) string {
	lines := strings.Split(completion, "\n")
	if len(lines) <= 1 {
		return completion
	}
	result := []string{lines[0]}
	for i := 1; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			result = append(result, "")
			continue
		}
		trimmedLine := strings.TrimLeft(line, " \t")
		result = append(result, baseIndent+getIndentLevel(trimmedLine)+trimmedLine)
	}
	return strings.Join(result, "\n")
}

func getIndentLevel(line string) string {
	if strings.HasPrefix(strings.TrimSpace(line), "}") {
		return ""
	}
	return "    "
}
