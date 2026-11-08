// Command nginx-users-ext-module serves the public OIDC and CASdoor sign-in
// routes as an external controller module. It runs the handlers
// internal/modules/usersext keeps in the artifact process, against the same
// app.ini and SQLite database the core and the built-in users-base module use.
//
// The artifact owns the whole external identity surface: the core registers the
// five public routes explicitly and dispatches them here, and answers 404 when
// the artifact is missing or disabled. There is no in-process fallback handler.
// The routes stay controller-local: a browser login callback belongs to the
// controller that issued the state cookie, so selecting a runtime node never
// tunnels it.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/usersext/moduleapi"
	"github.com/uozi-tech/cosy/logger"
)

// request is one JSON line of the worker protocol.
type request struct {
	Action string           `json:"action"`
	Params moduleapi.Params `json:"params"`
}

// envelope is the typed HTTP response modulehttp.Write understands. A login
// callback answers 302 with several Set-Cookie headers, so the multi-value
// header list travels in header_values; a map[string]string would join the
// cookies with commas and corrupt them.
type envelope struct {
	Status       int         `json:"status"`
	ContentType  string      `json:"content_type"`
	HeaderValues http.Header `json:"header_values,omitempty"`
	Body         string      `json:"body"`
	Base64       bool        `json:"base64"`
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
	scanner.Buffer(make([]byte, 0, 64<<10), 16<<20)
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
		return moduleapi.ErrorResponse(503, "users-ext module is unavailable: "+err.Error())
	}
	return module.Serve(context.Background(), input.Params)
}

func envelopeOf(response moduleapi.Response) envelope {
	return envelope{
		Status:       response.Status,
		ContentType:  response.ContentType,
		HeaderValues: response.Headers,
		Body:         base64.StdEncoding.EncodeToString(response.Body),
		Base64:       true,
	}
}
