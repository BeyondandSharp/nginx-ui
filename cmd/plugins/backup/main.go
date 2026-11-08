// Command nginx-backup-module serves the backup archive download and the
// auto-backup configuration HTTP API as an external controller module. It runs
// the handlers internal/modules/backup keeps for the runtime-node fallback in
// the artifact process, against the same app.ini and SQLite database the core
// uses.
//
// The backup archive service, the restore code and the auto-backup cron runner
// stay in the core. POST /api/restore and POST /api/setup/restore replace the
// application database and files and restart the process, so the artifact never
// mounts them. The archive download answers with ZIP bytes, so the worker
// envelope always base64-encodes the body.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/backup/moduleapi"
	"github.com/uozi-tech/cosy/logger"
)

// request is one JSON line of the worker protocol.
type request struct {
	Action string           `json:"action"`
	Params moduleapi.Params `json:"params"`
}

// envelope is the typed HTTP response modulehttp.Write understands. The backup
// download answers with ZIP bytes, so the body always travels base64 encoded.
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
	// The archive download answers a base64-encoded ZIP, so one protocol frame
	// can be much larger than a typical JSON action. Raise the frame limit well
	// above a small installation archive while keeping it bounded.
	scanner.Buffer(make([]byte, 0, 64<<10), 256<<20)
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
		return moduleapi.ErrorResponse(503, "backup module is unavailable: "+err.Error())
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
