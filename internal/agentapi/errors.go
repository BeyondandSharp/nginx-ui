package agentapi

import (
	"errors"
	"net/http"
)

// ErrNotFound is a generic missing-resource error for agent handlers and
// runtime implementations. It carries the 404 wire code.
var ErrNotFound error = notFoundError{}

type notFoundError struct{}

func (notFoundError) Error() string        { return "not found" }
func (notFoundError) AgentCode() string    { return CodeNotFound }
func (notFoundError) AgentHTTPStatus() int { return http.StatusNotFound }
func (notFoundError) AgentDetails() any    { return nil }

// CodedError lets the runtime core describe a failure without importing the
// HTTP layer. The agent maps it onto the stable wire error codes.
type CodedError interface {
	error
	AgentCode() string
	AgentHTTPStatus() int
	AgentDetails() any
}

// WriteCodedError writes err using its CodedError metadata, or a generic 500.
func WriteCodedError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var coded CodedError
	if errors.As(err, &coded) {
		WriteError(w, coded.AgentHTTPStatus(), coded.AgentCode(), coded.Error(), coded.AgentDetails())
		return
	}
	WriteError(w, http.StatusInternalServerError, CodeInternal, err.Error(), nil)
}
