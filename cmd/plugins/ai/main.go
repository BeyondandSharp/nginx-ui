// Command nginx-ai-module serves the AI capability as an external controller
// module. It answers the migrated HTTP endpoints over the storage gateway and
// serves the code completion WebSocket in NGINX_UI_PLUGIN mode.
//
// Authentication, service-token verification and the MCP transport stay in the
// core. This artifact only reads and writes the ai/sessions and ai/config
// collections through the least-privilege storage grant.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/ai/moduleapi"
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

var (
	serverOnce sync.Once
	server     *moduleapi.Server
	serverErr  error
)

// moduleServer connects to the storage gateway lazily. An artifact the host
// started without a storage grant answers 503 instead of crashing.
func moduleServer() (*moduleapi.Server, error) {
	serverOnce.Do(func() {
		server, serverErr = moduleapi.NewFromEnv()
	})
	return server, serverErr
}

func main() {
	// A WebSocket process is started with the original request exported. The
	// core owns the upgrade and pipes frames through stdin/stdout.
	if path := os.Getenv("NGINX_UI_PLUGIN_PATH"); path != "" {
		serveWebSocket(path)
		return
	}
	serveWorker()
}

func serveWorker() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var input request
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			_ = encoder.Encode(envelopeOf(moduleapi.ErrorResponse(400, "invalid request")))
			continue
		}
		_ = encoder.Encode(envelopeOf(handle(input)))
	}
}

func serveWebSocket(path string) {
	module, err := moduleServer()
	if err != nil {
		return
	}
	_, _ = module.ServeWS(context.Background(), path, os.Stdin, os.Stdout)
}

func handle(input request) moduleapi.Response {
	if !strings.EqualFold(input.Action, "http") {
		return moduleapi.ErrorResponse(400, "unsupported action "+input.Action)
	}
	module, err := moduleServer()
	if err != nil {
		return moduleapi.ErrorResponse(503, "ai module storage is unavailable: "+err.Error())
	}
	return module.Serve(context.Background(), input.Params)
}

func envelopeOf(response moduleapi.Response) envelope {
	return envelope{
		Status:      response.Status,
		ContentType: response.ContentType,
		Body:        string(response.Body),
	}
}
