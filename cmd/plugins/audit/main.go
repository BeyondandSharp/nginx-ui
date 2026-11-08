// Command nginx-audit-module serves the audit read API as an external
// controller module. Request recording, the JSONL audit file, rotation and
// retention stay in the core; this artifact only reads the read-only
// audit/events and audit/module-actions collections through the storage
// gateway.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/audit/moduleapi"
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

// moduleServer connects to the storage gateway lazily. An artifact that the
// host started without a storage grant answers 503 instead of crashing.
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
		return moduleapi.ErrorResponse(503, "audit module storage is unavailable: "+err.Error())
	}
	return module.Serve(context.Background(), input.Params)
}

func envelopeOf(response moduleapi.Response) envelope {
	return envelope{
		Status:      response.Status,
		ContentType: response.ContentType,
		Headers:     response.Headers,
		Body:        string(response.Body),
	}
}
