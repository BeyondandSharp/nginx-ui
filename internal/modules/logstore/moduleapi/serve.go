package moduleapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	nginxlog "github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog"
	"github.com/uozi-tech/cosy/logger"
)

// SocketEnv names the unix socket the host expects the daemon to serve. It
// mirrors the variable the supervised daemon runtime exports.
const SocketEnv = "NGINX_UI_MODULE_SOCKET"

// shutdownTimeout bounds the graceful HTTP shutdown when the daemon receives
// SIGTERM. It stays below the host stop timeout (5s) so the services still get
// their shutdown window before the host escalates to SIGKILL.
const shutdownTimeout = 3 * time.Second

// envelope is the typed HTTP response modulehttp.Write understands. The body is
// base64 encoded so a non-JSON answer still travels intact, exactly like the
// worker artifacts.
type envelope struct {
	Status      int               `json:"status"`
	ContentType string            `json:"content_type"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body"`
	Base64      bool              `json:"base64"`
}

// actionRequest is one daemon action. The params stay raw until the action is
// known to be an HTTP request, so an unknown action can answer without decoding
// a payload it does not understand.
type actionRequest struct {
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

// Health describes the daemon process for GET /healthz. It is deliberately
// cheap and side-effect free.
type Health struct {
	OK       bool   `json:"ok"`
	Module   string `json:"module"`
	Runtime  string `json:"runtime"`
	Services bool   `json:"services"`
	Schedule bool   `json:"scheduler"`
	// ServiceInitCount counts service starts in this process. A resident daemon
	// reports one; the core reports zero on its own counter.
	ServiceInitCount int64 `json:"service_init_count"`
}

// HealthState builds the health document of this process.
func (s *Server) HealthState() Health {
	name := strings.TrimSpace(os.Getenv("NGINX_UI_MODULE_NAME"))
	if name == "" {
		name = "log-store"
	}
	return Health{
		OK:               true,
		Module:           name,
		Runtime:          "daemon",
		Services:         s.ServicesInitialized(),
		Schedule:         s.SchedulerRunning(),
		ServiceInitCount: nginxlog.ServicesInitCount(),
	}
}

// Handler returns the daemon HTTP handler: GET /healthz and POST /action.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/action", s.handleAction)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", JSONContentType)
	_ = json.NewEncoder(w).Encode(s.HealthState())
}

func (s *Server) handleAction(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var input actionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, request.Body, 16<<20)).Decode(&input); err != nil {
		http.Error(w, "invalid request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(input.Action), "http") {
		writeEnvelope(w, ErrorResponse(http.StatusBadRequest, "unsupported action "+input.Action))
		return
	}
	var params Params
	if len(input.Params) > 0 {
		if err := json.Unmarshal(input.Params, &params); err != nil {
			http.Error(w, "invalid params: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	writeEnvelope(w, s.Serve(request.Context(), params))
}

// writeEnvelope serializes one response. The HTTP response itself is always
// 200 when the action ran: the module call succeeded, and the handler status is
// carried inside the envelope for modulehttp.Write to replay.
func writeEnvelope(w http.ResponseWriter, response Response) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(envelope{
		Status:      response.Status,
		ContentType: response.ContentType,
		Headers:     response.Headers,
		Body:        base64.StdEncoding.EncodeToString(response.Body),
		Base64:      true,
	})
}

// ListenAndServe binds the daemon unix socket and serves the action protocol
// until ctx is cancelled or the listener fails. It removes the socket path on
// return so a later start never binds to a stale file.
func (s *Server) ListenAndServe(ctx context.Context, socket string) error {
	socket = strings.TrimSpace(socket)
	if socket == "" {
		return fmt.Errorf("%s is not set", SocketEnv)
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return fmt.Errorf("create daemon socket directory: %w", err)
	}
	// The host removes a stale socket before it starts the process. Removing it
	// here as well would let a second daemon steal the path, so the daemon only
	// cleans up its own socket on exit.
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return fmt.Errorf("listen on daemon socket: %w", err)
	}
	defer func() {
		_ = listener.Close()
		_ = os.Remove(socket)
	}()

	server := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Warnf("Log-store daemon HTTP shutdown: %v", err)
		}
	}()

	err = server.Serve(listener)
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		<-done
		return nil
	}
	return fmt.Errorf("serve daemon socket: %w", err)
}
