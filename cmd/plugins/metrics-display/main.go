// Command nginx-metrics-display-module serves the dashboard analytics API as an
// external controller module. The collector, the analytics history and the node
// map stay in the core; this artifact reads the rendered payloads from the
// read-only metrics collections through the storage gateway and forwards them,
// so the HTTP and WebSocket wire shapes and cadence are unchanged.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/metricsdisplay/moduleapi"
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

// moduleServer connects to the storage gateway lazily. An artifact that the
// host started without a storage grant answers 503 instead of crashing.
func moduleServer() (*moduleapi.Server, error) {
	serverOnce.Do(func() {
		server, serverErr = moduleapi.NewFromEnv()
	})
	return server, serverErr
}

func main() {
	// A WebSocket upgrade starts the process once per connection with the
	// original request exported; a worker action reads JSON lines on stdin.
	if os.Getenv("NGINX_UI_PLUGIN") != "" {
		runStream()
		return
	}
	runWorker()
}

// runStream writes one analytics frame per line to stdout. The core pipes each
// line to the WebSocket client and kills the process when the client goes away.
func runStream() {
	module, err := moduleServer()
	if err != nil {
		fmt.Fprintln(os.Stderr, "metrics-display storage is unavailable:", err)
		return
	}
	path := os.Getenv("NGINX_UI_PLUGIN_PATH")
	if err := module.Stream(context.Background(), path, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "metrics-display stream:", err)
	}
}

func runWorker() {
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

func handle(input request) moduleapi.Response {
	if !strings.EqualFold(input.Action, "http") {
		return moduleapi.ErrorResponse(400, "unsupported action "+input.Action)
	}
	module, err := moduleServer()
	if err != nil {
		return moduleapi.ErrorResponse(503, "metrics-display storage is unavailable: "+err.Error())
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
