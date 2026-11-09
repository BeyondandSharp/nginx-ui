// Command nginx-nodes-module serves the node and namespace management HTTP API
// as an external controller module. It runs the handlers
// internal/modules/nodes keeps in the artifact process, against the same
// app.ini and SQLite database the core uses.
//
// The enabled-node WebSocket (GET /api/nodes/enabled) stays core-owned: it reads
// the core's in-process analytic node map and must keep working when the
// artifact is disabled or removed. Node transport, request authentication and
// the credential crypto helpers also stay in the core and are linked here like
// any other library.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/nodes/moduleapi"
	"github.com/uozi-tech/cosy/logger"
)

// request is one JSON line of the worker protocol.
type request struct {
	Action string           `json:"action"`
	Params moduleapi.Params `json:"params"`
}

// envelope is the typed HTTP response modulehttp.Write understands. The
// response body is base64 encoded so a non-JSON answer still travels intact.
// The audit markers tell the core process to redact the recorded request or
// response body.
type envelope struct {
	Status      int               `json:"status"`
	ContentType string            `json:"content_type"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body"`
	Base64      bool              `json:"base64"`
	// SensitiveRequest and SensitiveResponse are set when a handler marked the
	// request or response as carrying credential material. The core audit
	// middleware records the request in the core process, so the marker has to
	// travel back with the answer.
	SensitiveRequest  bool `json:"sensitive_request,omitempty"`
	SensitiveResponse bool `json:"sensitive_response,omitempty"`
}

var (
	serverOnce sync.Once
	server     *moduleapi.Server
	serverErr  error
)

// moduleServer initializes the settings, database and Gin engine exactly once.
// An artifact started without a readable configuration path answers 503 on
// every action instead of crashing the worker.
func moduleServer() (*moduleapi.Server, error) {
	serverOnce.Do(func() {
		server, serverErr = moduleapi.NewFromEnv()
	})
	return server, serverErr
}

func main() {
	// An artifact's stdout is the worker protocol. The core packages this
	// artifact links log debug and info lines to stdout, so the process
	// standard output is redirected to stderr and the original handle is kept
	// for protocol frames.
	protocolOut := os.Stdout
	os.Stdout = os.Stderr
	logger.Init("release")

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 32<<20)
	encoder := json.NewEncoder(protocolOut)
	for scanner.Scan() {
		var input request
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			_ = encoder.Encode(envelopeOf(moduleapi.ErrorResponse(400, "invalid request")))
			continue
		}
		_ = encoder.Encode(envelopeOf(handle(input)))
	}
}

func handle(input request) moduleapi.Response {
	if !strings.EqualFold(input.Action, "http") {
		return moduleapi.ErrorResponse(400, "unsupported action "+input.Action)
	}
	module, err := moduleServer()
	if err != nil {
		return moduleapi.ErrorResponse(503, "nodes module is unavailable: "+err.Error())
	}
	return module.Serve(context.Background(), input.Params)
}

func envelopeOf(response moduleapi.Response) envelope {
	return envelope{
		Status:            response.Status,
		ContentType:       response.ContentType,
		Headers:           response.Headers,
		Body:              base64.StdEncoding.EncodeToString(response.Body),
		Base64:            true,
		SensitiveRequest:  response.SensitiveRequest,
		SensitiveResponse: response.SensitiveResponse,
	}
}
