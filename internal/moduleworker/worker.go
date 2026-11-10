// Package moduleworker implements the JSON-lines worker protocol shared by the
// HTTP controller artifacts, so every artifact main is a few lines of wiring.
package moduleworker

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
)

// Options controls one worker loop.
type Options struct {
	// Base64 encodes the response body, for artifacts that stream binary data.
	Base64 bool
	// RedirectStdout sends the linked core packages' logs to stderr and keeps
	// stdout for the protocol frames. Output is captured before the redirect.
	RedirectStdout bool
	// Output receives the protocol frames. Defaults to stdout at call time; an
	// artifact that already redirected stdout passes its saved handle.
	Output io.Writer
	// Init runs after the redirect, so a logger initialized here writes to
	// stderr instead of the protocol stream.
	Init func()
	// BufferSize is the largest accepted protocol line.
	BufferSize int
	// ErrorResponse renders protocol errors. Artifacts keep their previous
	// error shape by passing their moduleapi.ErrorResponse.
	ErrorResponse func(status int, message string) modulekit.Response
}

// Envelope is the typed HTTP response the core dispatches.
type Envelope struct {
	Status            int               `json:"status"`
	ContentType       string            `json:"content_type"`
	Headers           map[string]string `json:"headers,omitempty"`
	HeaderValues      http.Header       `json:"header_values,omitempty"`
	Body              string            `json:"body"`
	Base64            bool              `json:"base64,omitempty"`
	SensitiveRequest  bool              `json:"sensitive_request,omitempty"`
	SensitiveResponse bool              `json:"sensitive_response,omitempty"`
}

type request[P any] struct {
	Action string `json:"action"`
	Params P      `json:"params"`
}

// Lazy builds a value once, on first use. Artifacts use it to postpone loading
// app.ini or opening the storage gateway until the first request.
func Lazy[T any](build func() (T, error)) func() (T, error) {
	var (
		once  sync.Once
		value T
		err   error
	)
	return func() (T, error) {
		once.Do(func() {
			value, err = build()
		})
		return value, err
	}
}

// Run serves the worker protocol until stdin closes. Additional action
// handlers run before the http action; a handler that returns true ends the
// run, which is how one-shot streaming actions are served.
func Run[P any](options Options, serve func(context.Context, P) modulekit.Response, actions ...func(action string, params P) bool) {
	out := options.Output
	if out == nil {
		out = os.Stdout
	}
	if options.RedirectStdout {
		out = redirectProtocolOutput()
	}
	if options.Init != nil {
		options.Init()
	}
	if options.BufferSize <= 0 {
		options.BufferSize = 8 << 20
	}
	fail := options.ErrorResponse
	if fail == nil {
		fail = modulekit.ErrorResponse
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), options.BufferSize)
	encoder := json.NewEncoder(out)

	write := func(response modulekit.Response) {
		envelope := Envelope{
			Status:            response.Status,
			ContentType:       response.ContentType,
			Headers:           response.Headers,
			HeaderValues:      response.HeaderValues,
			SensitiveRequest:  response.SensitiveRequest,
			SensitiveResponse: response.SensitiveResponse,
			Body:              string(response.Body),
		}
		if options.Base64 {
			envelope.Body = base64.StdEncoding.EncodeToString(response.Body)
			envelope.Base64 = true
		}
		_ = encoder.Encode(envelope)
	}

	for scanner.Scan() {
		var input request[P]
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			write(fail(400, "invalid request"))
			continue
		}
		handled := false
		for _, action := range actions {
			if action(input.Action, input.Params) {
				handled = true
				break
			}
		}
		if handled {
			return
		}
		if !strings.EqualFold(input.Action, "http") {
			write(fail(400, "unsupported action "+input.Action))
			continue
		}
		write(serve(context.Background(), input.Params))
	}
}
