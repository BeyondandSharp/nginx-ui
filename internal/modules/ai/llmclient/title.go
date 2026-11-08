package llmclient

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/sashabaranov/go-openai"
)

// GenerateSessionTitle generates a concise title for an LLM session from the
// conversation context, using the saved model.
func GenerateSessionTitle(ctx context.Context, cfg Config, messages []openai.ChatCompletionMessage) (string, error) {
	client, err := NewClient(cfg)
	if err != nil {
		return "", fmt.Errorf("failed to get LLM client: %w", err)
	}

	messageContext := extractContextForTitleGeneration(messages)
	if messageContext == "" {
		return "New Session", nil
	}

	systemMessage := openai.ChatCompletionMessage{
		Role: openai.ChatMessageRoleSystem,
		Content: `You are a helpful assistant that generates concise, descriptive titles for chat sessions.
Based on the conversation context provided, generate a short title (2-6 words) that captures the main topic or purpose.
The title should be clear, specific, and professional.
Respond only with the title, no additional text or formatting.`,
	}
	userMessage := openai.ChatCompletionMessage{
		Role:    openai.ChatMessageRoleUser,
		Content: fmt.Sprintf("Generate a title for this conversation:\n\n%s", messageContext),
	}
	request := openai.ChatCompletionRequest{
		Model: cfg.Model, Messages: []openai.ChatCompletionMessage{systemMessage, userMessage},
		MaxCompletionTokens: 20,
	}
	response, err := client.CreateChatCompletion(ctx, request)
	if err != nil {
		return "", fmt.Errorf("failed to generate title: %w", err)
	}
	if len(response.Choices) == 0 {
		return "New Session", nil
	}
	title := sanitizeTitle(strings.TrimSpace(response.Choices[0].Message.Content))
	if title == "" {
		return "New Session", nil
	}
	return title, nil
}

func extractContextForTitleGeneration(messages []openai.ChatCompletionMessage) string {
	if len(messages) == 0 {
		return ""
	}
	var contextBuilder strings.Builder
	messageCount := 0
	const maxMessages = 3
	const maxLength = 800
	for _, message := range messages {
		if messageCount >= maxMessages {
			break
		}
		if message.Role == openai.ChatMessageRoleSystem {
			continue
		}
		content := strings.TrimSpace(message.Content)
		if content == "" {
			continue
		}
		rolePrefix := ""
		switch message.Role {
		case openai.ChatMessageRoleUser:
			rolePrefix = "User: "
		case openai.ChatMessageRoleAssistant:
			rolePrefix = "Assistant: "
		}
		content = truncateRunes(content, 200)
		newContent := fmt.Sprintf("%s%s\n", rolePrefix, content)
		if contextBuilder.Len()+len(newContent) > maxLength {
			break
		}
		contextBuilder.WriteString(newContent)
		messageCount++
	}
	return contextBuilder.String()
}

func truncateRunes(value string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	count := 0
	for offset := range value {
		if count == maxRunes {
			return value[:offset] + "..."
		}
		count++
	}
	return value
}

func sanitizeTitle(title string) string {
	title = strings.Trim(title, `"'`)
	if strings.HasPrefix(strings.ToLower(title), "title:") {
		title = strings.TrimSpace(title[6:])
	}
	if utf8.RuneCountInString(title) > 50 {
		title = truncateRunes(title, 47)
	}
	title = strings.ReplaceAll(title, "\n", " ")
	title = strings.ReplaceAll(title, "\r", " ")
	for strings.Contains(title, "  ") {
		title = strings.ReplaceAll(title, "  ", " ")
	}
	return strings.TrimSpace(title)
}
