package moduleapi

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modules/ai/llmclient"
)

// CodeCompletionPath is the WebSocket endpoint served by the artifact.
const CodeCompletionPath = "/api/code_completion"

// ServeWS serves the code completion WebSocket. The core owns the WebSocket
// upgrade and pipes text frames through the process stdin/stdout: one JSON
// request per line in, one JSON response per line out. handled is false when
// the requested path is not the code completion endpoint.
func (s *Server) ServeWS(ctx context.Context, path string, input io.Reader, output io.Writer) (bool, error) {
	if strings.TrimSuffix(path, "/") != CodeCompletionPath {
		return false, nil
	}
	data, secrets, _, err := s.readConfig(ctx)
	if err != nil {
		return true, err
	}
	if !data.EnableCodeCompletion {
		// The builtin handler refused the handshake when the feature was off;
		// the core has already upgraded by the time the artifact runs, so the
		// connection is closed without a completion.
		return true, llmclient.ErrCodeCompletionNotEnabled
	}
	cfg := llmConfig(data, secrets)

	decoder := json.NewDecoder(input)
	encoder := json.NewEncoder(output)
	var writeMu sync.Mutex
	for {
		var request llmclient.CodeCompletionRequest
		if err := decoder.Decode(&request); err != nil {
			if err == io.EOF {
				return true, nil
			}
			return true, err
		}
		request.UserID = s.userID
		go func(request llmclient.CodeCompletionRequest) {
			start := time.Now()
			completed, err := llmclient.Send(ctx, cfg, &request)
			if err != nil {
				// The builtin handler logged the failure and sent no message.
				return
			}
			writeMu.Lock()
			defer writeMu.Unlock()
			_ = encoder.Encode(map[string]any{
				"code":          completed,
				"request_id":    request.RequestID,
				"completion_ms": time.Since(start).Milliseconds(),
			})
		}(request)
	}
}
