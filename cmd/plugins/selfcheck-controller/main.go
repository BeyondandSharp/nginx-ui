// Command nginx-selfcheck-controller-module serves the self-check API as an
// external controller module. A full node runs the in-process checks through
// this artifact; the first-run setup routes and the runtime-node fallback stay
// in the core.
//
// internal/self_check reads the core settings, so the artifact loads app.ini
// once from NGINX_UI_CONFIG_PATH before it answers an action. A missing path
// degrades to the zero-value settings instead of failing the process.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/modules/selfcheck/moduleapi"
	"github.com/uozi-tech/cosy/logger"
)

// request is one JSON line of the worker protocol.
type request struct {
	Action string           `json:"action"`
	Params moduleapi.Params `json:"params"`
}

// envelope is the typed HTTP response modulehttp.Write understands.
type envelope struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Body        string `json:"body"`
}

func main() {
	// An artifact's stdout is the worker protocol. The core packages this
	// artifact links log debug and info lines to stdout, so the process
	// standard output is redirected to stderr and the original handle is kept
	// for protocol frames.
	protocolOut := os.Stdout
	os.Stdout = os.Stderr
	logger.Init("release")

	// A WebSocket upgrade starts the process once per connection with the
	// original request exported. The probe does not read core settings, so it
	// does not pay for loading app.ini.
	if os.Getenv("NGINX_UI_PLUGIN") != "" {
		if err := moduleapi.ServeWebSocket(os.Stdin, protocolOut); err != nil {
			os.Exit(1)
		}
		return
	}
	runWorker(protocolOut)
}

func runWorker(out *os.File) {
	// The worker is long-lived, so the settings and the task list are built
	// exactly once before the first request.
	moduleapi.Prepare()

	server := moduleapi.New()
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	encoder := json.NewEncoder(out)
	for scanner.Scan() {
		var input request
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			_ = encoder.Encode(envelopeOf(moduleapi.ErrorResponse(http.StatusBadRequest, "invalid request")))
			continue
		}
		_ = encoder.Encode(envelopeOf(handle(server, input)))
	}
}

func handle(server *moduleapi.Server, input request) moduleapi.Response {
	if !strings.EqualFold(input.Action, "http") {
		return moduleapi.ErrorResponse(http.StatusBadRequest, "unsupported action "+input.Action)
	}
	return server.Serve(context.Background(), input.Params)
}

func envelopeOf(response moduleapi.Response) envelope {
	return envelope{
		Status:      response.Status,
		ContentType: response.ContentType,
		Body:        string(response.Body),
	}
}
