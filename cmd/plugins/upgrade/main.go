// Command nginx-upgrade-module serves the upgrade discovery API as an external
// controller module.
//
// The artifact answers release metadata, the running version and the upgrade
// channel. The upgrade execution stays in the core: POST /api/upgrade/perform
// is a WebSocket route owned by router/routers.go because it runs
// internal/upgrader and restarts this process through risefront.
package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/upgrade/moduleapi"
)

// request is one JSON line of the worker protocol.
type request struct {
	Action string           `json:"action"`
	Params moduleapi.Params `json:"params"`
}

// envelope is the typed HTTP response modulehttp.Write understands.
type envelope struct {
	Status      int               `json:"status"`
	ContentType string            `json:"content_type"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body"`
}

var (
	serverOnce sync.Once
	server     *moduleapi.Server
	serverErr  error
)

// moduleServer initializes the core settings lazily. An artifact started
// without a configuration path answers 503 instead of crashing the worker.
func moduleServer() (*moduleapi.Server, error) {
	serverOnce.Do(func() {
		server, serverErr = moduleapi.NewFromEnv()
	})
	return server, serverErr
}

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64<<10), 8<<20)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var input request
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			_ = encoder.Encode(envelopeOf(errorResponse(400, "invalid request")))
			continue
		}
		_ = encoder.Encode(envelopeOf(handle(input)))
	}
}

func handle(input request) moduleapi.Response {
	if !strings.EqualFold(input.Action, "http") {
		return errorResponse(400, "unsupported action "+input.Action)
	}
	module, err := moduleServer()
	if err != nil {
		return errorResponse(503, "upgrade module is unavailable: "+err.Error())
	}
	return module.Serve(input.Params)
}

func errorResponse(status int, message string) moduleapi.Response {
	body, _ := json.Marshal(map[string]any{"code": status, "message": message})
	return moduleapi.Response{
		Status:      status,
		ContentType: moduleapi.JSONContentType,
		Body:        body,
	}
}

func envelopeOf(response moduleapi.Response) envelope {
	return envelope{
		Status:      response.Status,
		ContentType: response.ContentType,
		Headers:     response.Headers,
		Body:        string(response.Body),
	}
}
