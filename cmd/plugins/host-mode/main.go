// Command nginx-host-mode-module serves the host setup wizard HTTP API as an
// external controller module. It runs the handlers internal/modules/hostmode
// keeps for the core fallback in the artifact process, against the same app.ini
// the core uses.
//
// The SSH transport (internal/host/ssh), the setup rendering/verification
// service (internal/host/setup), the nginx host runner state and the host
// settings fields stay in the core: the wizard snapshots and the nginx control
// path both use them, and the settings module owns the values the wizard
// finally saves. The artifact never opens the controller database; it needs
// only the configuration file, so the worker is CGO-free.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/hostmode/moduleapi"
	"github.com/uozi-tech/cosy/logger"
)

// request is one JSON line of the worker protocol.
type request struct {
	Action string           `json:"action"`
	Params moduleapi.Params `json:"params"`
}

// envelope is the typed HTTP response modulehttp.Write understands. The
// envelope is the standard worker shape, so the body always travels base64
// encoded even though every host setup answer is JSON.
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

// moduleServer initializes the settings and Gin engine exactly once. An artifact
// started without a readable configuration path answers 503 on every action
// instead of crashing the worker.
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
		return moduleapi.ErrorResponse(503, "host-mode module is unavailable: "+err.Error())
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
