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
		// The streaming dispatcher starts a one-shot child and sends one
		// http_stream request. The typed start line and the raw SSE bytes
		// share stdout, so the response is written by hand and the process
		// exits after the stream ends.
		if strings.EqualFold(input.Action, "http_stream") {
			serveStream(input.Params)
			return
		}
		_ = encoder.Encode(envelopeOf(handle(input)))
	}
}

// serveStream answers one http_stream request. The first stdout line is always
// the typed start line; a stream start line is followed by raw SSE frames.
func serveStream(params moduleapi.Params) {
	writer := bufio.NewWriterSize(os.Stdout, 64<<10)
	defer writer.Flush()
	encoder := json.NewEncoder(writer)
	module, err := moduleServer()
	if err != nil {
		_ = encoder.Encode(moduleapi.StreamStart{
			Status: 503, ContentType: moduleapi.JSONContentType,
			Body: "ai module storage is unavailable: " + err.Error(),
		})
		_ = writer.Flush()
		return
	}
	response, frames, handled := module.StreamChat(context.Background(), params)
	if !handled {
		_ = encoder.Encode(moduleapi.StreamStart{
			Status: 404, ContentType: moduleapi.JSONContentType,
			Body: `{"code":404,"message":"not found"}`,
		})
		_ = writer.Flush()
		return
	}
	if response != nil {
		// A buffered answer (validation, unavailable configuration) travels in
		// the start line and the core writes it with modulehttp.Write.
		_ = encoder.Encode(moduleapi.StreamStart{
			Status: response.Status, ContentType: response.ContentType,
			Body: string(response.Body),
		})
		_ = writer.Flush()
		return
	}
	_ = encoder.Encode(moduleapi.StreamStart{
		Stream: true, Status: 200, ContentType: moduleapi.SSEContentType,
		Headers: moduleapi.SSEHeaders(),
	})
	if err := writer.Flush(); err != nil {
		return
	}
	for frame := range frames {
		if _, err := writer.Write(frame); err != nil {
			return
		}
		if err := writer.Flush(); err != nil {
			return
		}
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
