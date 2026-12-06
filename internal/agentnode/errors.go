package agentnode

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy/logger"
)

// Error is a failed agent request whose answer the controller can relay. Status
// is the HTTP status the API handler should return; Message is safe to show to
// the user (it never contains the node URL or credential).
type Error struct {
	Status  int
	Message string
	// Err keeps the underlying cause for logs. It is never serialized.
	Err error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Err != nil {
		return fmt.Sprintf("agent request failed: %s: %v", e.Message, e.Err)
	}
	return "agent request failed: " + e.Message
}

// Unwrap exposes the underlying cause to errors.Is/errors.As.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// WriteError aborts the request with the status and message of an agent error.
// An error that is not an agentnode.Error means the handler itself failed before
// or after the agent call; it is logged and reported as a generic server error
// so no internals leak to the browser.
func WriteError(c *gin.Context, err error) {
	if err == nil {
		return
	}
	var agentErr *Error
	if errors.As(err, &agentErr) && agentErr.Status != 0 {
		c.AbortWithStatusJSON(agentErr.Status, gin.H{"message": agentErr.Message})
		return
	}
	logger.Error(err)
	c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{
		"message": "failed to handle the request on the agent node",
	})
}

// transportFailure is used when the agent answered nothing: connection refused,
// DNS failure, timeout or a broken response body. A read can be retried by
// refreshing; a write may or may not have been applied, so it is reported as an
// unknown outcome and is never retried automatically.
func transportFailure(node *model.Node, method string, cause error) *Error {
	if isReadMethod(method) {
		return &Error{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s is unreachable", nodeLabel(node)),
			Err:     cause,
		}
	}
	return &Error{
		Status: http.StatusGatewayTimeout,
		Message: fmt.Sprintf(
			"agent node %s did not answer; the outcome is unknown — reload the page to verify",
			nodeLabel(node)),
		Err: cause,
	}
}

// responseFailure maps an HTTP error response of the agent to the status the
// controller returns. The agent answered, so its status and message are relayed
// as-is; only an authentication failure of the controller's own node credential
// is rewritten, because a 401 would sign the browser out for a reason that says
// nothing about the caller's session.
func responseFailure(node *model.Node, status int, body []byte) error {
	if status == http.StatusUnauthorized || status == http.StatusProxyAuthRequired {
		return &Error{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s rejected the controller credential", nodeLabel(node)),
			Err:     fmt.Errorf("agent returned HTTP %d", status),
		}
	}
	if status < 400 || status > 599 {
		// Redirects and informational answers cannot be relayed sensibly; the
		// agent contract only answers 2xx and errors.
		return &Error{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s returned an unexpected response", nodeLabel(node)),
			Err:     fmt.Errorf("agent returned HTTP %d", status),
		}
	}
	message := agentErrorMessage(body)
	if message == "" {
		message = http.StatusText(status)
		if message == "" {
			message = fmt.Sprintf("agent node %s returned HTTP %d", nodeLabel(node), status)
		}
	}
	return &Error{Status: status, Message: message}
}

// agentErrorMessage extracts the message of an agent error body and applies
// the cosy {n} parameter convention. Agent errors use the cosy shape
// {"scope":"...","code":...,"message":"...","params":[...]}; a message such as
// "nginx error: {0}" is meaningless until its parameter is substituted.
func agentErrorMessage(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var payload struct {
		Message string   `json:"message"`
		Params  []string `json:"params"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	return expandErrorParams(payload.Message, payload.Params)
}

// expandErrorParams substitutes the cosy {n} placeholders of an agent error
// message with the matching params, mirroring cosy.Error.Error: the first
// occurrence of {n} is replaced by params[n]. A missing param or an index out of
// range leaves the placeholder untouched, so the message is never corrupted and
// a malformed agent payload cannot panic the controller.
func expandErrorParams(message string, params []string) string {
	for index, param := range params {
		message = strings.Replace(message, fmt.Sprintf("{%d}", index), param, 1)
	}
	return message
}

func isReadMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func nodeLabel(node *model.Node) string {
	if node == nil {
		return "unknown"
	}
	if node.Name != "" {
		return node.Name
	}
	return fmt.Sprintf("#%d", node.ID)
}
