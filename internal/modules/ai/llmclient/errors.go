package llmclient

import (
	"fmt"
	"strings"
)

// Error is the cosy-compatible error shape the controller returned for the
// /api/llm endpoints. The artifact cannot link cosy, so the important part -
// the scope, the numeric code and the rendered message - is reproduced here.
type Error struct {
	Scope   string   `json:"scope,omitempty"`
	Code    int32    `json:"code"`
	Message string   `json:"message"`
	Params  []string `json:"params,omitempty"`
}

func (e *Error) Error() string {
	message := e.Message
	for index, param := range e.Params {
		message = strings.Replace(message, fmt.Sprintf("{%d}", index), param, 1)
	}
	return message
}

func newError(code int32, message string, params ...string) *Error {
	return &Error{Scope: "llm", Code: code, Message: message, Params: params}
}

var (
	// ErrCodeCompletionNotEnabled keeps the numeric code of the builtin.
	ErrCodeCompletionNotEnabled = newError(400, "code completion is not enabled")
	ErrModelListUnauthorized    = newError(40101, "The provider rejected the API token")
	ErrModelListUnsupported     = newError(40102, "The endpoint does not provide a model list")
	ErrModelListTimeout         = newError(40103, "Timed out connecting to the endpoint")
	ErrModelListTokenRequired   = newError(40106, "Enter the API token again to list models from a different endpoint")

	ErrChatModelNotEnabled        = newError(40201, "Model {0} is not enabled for the assistant")
	ErrThinkingLevelNotConfigured = newError(40202, "Thinking level {0} is not configured for model {1}")
	ErrDuplicateChatModel         = newError(40203, "Model {0} is listed more than once")
	ErrUnknownThinkingPreset      = newError(40204, "Unknown thinking preset: {0}")
	ErrUnknownThinkingLevel       = newError(40205, "Unknown thinking level: {0}")
)

// ModelListUpstream is the provider error of a model list request.
func ModelListUpstream(message string) *Error {
	return newError(40104, "The endpoint returned an error: {0}", message)
}

// ModelListUnreachable is the connection failure of a model list request.
func ModelListUnreachable(message string) *Error {
	return newError(40105, "Unable to reach the endpoint: {0}", message)
}
