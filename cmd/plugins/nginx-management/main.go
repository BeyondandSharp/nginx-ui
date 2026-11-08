// Command nginx-nginx-management-module serves the nginx management HTTP API
// as an external controller module. It runs the handlers
// internal/modules/nginxmanagement keeps for the runtime-node fallback in the
// artifact process, against the same app.ini and SQLite database the core uses.
//
// The site navigation, HTTPS onboarding and upstream availability WebSockets
// stay core-owned: they expose in-memory state a module process cannot own.
// The core also keeps the stateful site-navigation and upstream availability
// reads, the ingress apply queue and the public maintenance pages. The runtime
// (minimal-agent) node fallback stays in the core because a minimal agent
// cannot host a controller artifact.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/moduleapi"
	"github.com/uozi-tech/cosy/logger"
)

// request is one JSON line of the worker protocol.
type request struct {
	Action string           `json:"action"`
	Params moduleapi.Params `json:"params"`
}

// envelope is the typed HTTP response modulehttp.Write understands. The
// response body is base64 encoded so a non-JSON answer still travels intact.
type envelope struct {
	Status      int               `json:"status"`
	ContentType string            `json:"content_type"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body"`
	Base64      bool              `json:"base64"`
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
		return moduleapi.ErrorResponse(503, "nginx-management module is unavailable: "+err.Error())
	}
	return module.Serve(context.Background(), input.Params)
}

func envelopeOf(response moduleapi.Response) envelope {
	return envelope{
		Status:      response.Status,
		ContentType: response.ContentType,
		Headers:     response.Headers,
		Body:        base64.StdEncoding.EncodeToString(response.Body),
		Base64:      true,
	}
}
