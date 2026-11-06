// Package agent implements the minimal network edge between the controller and
// the embedded runtime core. It verifies signed requests, pairs controllers,
// enforces request limits, and forwards primitive operations without owning any
// nginx business logic or persistent database.
package agent

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth/signing"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/config"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// Core is the runtime surface the agent exposes. The embedded runtime core
// implements it; tests provide a fake.
type Core interface {
	Info(ctx context.Context) (agentapi.Info, error)
	Status(ctx context.Context) (agentapi.Status, error)
	Apply(ctx context.Context, request *agentapi.ApplyRequest) (*agentapi.ApplyResult, error)
	Test(ctx context.Context) (agentapi.ControlResult, error)
	Reload(ctx context.Context) (agentapi.ControlResult, error)
	Restart(ctx context.Context) (agentapi.Operation, error)
	Operation(ctx context.Context, id string) (agentapi.Operation, bool)
	ReadFile(ctx context.Context, path string) (agentapi.FilePayload, error)
	StatFile(ctx context.Context, path string) (agentapi.FileEntry, error)
	ListFiles(ctx context.Context, dir string) ([]agentapi.FileEntry, error)
	ReadLogs(ctx context.Context, path string, offset int64, limit int) (agentapi.LogPage, error)
	TailLogs(ctx context.Context, path string, writer io.Writer, follow bool) error
	Journal(ctx context.Context) (agentapi.Journal, error)
}

// Server is the agent HTTP edge.
type Server struct {
	cfg       *config.Config
	core      Core
	store     *Store
	verifier  *signing.Verifier
	logger    *slog.Logger
	version   string
	modules   *ModuleHost
	duplex    *ModuleHost
	logs      *ModuleHost
	dns       *ModuleHost
	acme      *ModuleHost
	reboot    *ModuleHost
	selfcheck *ModuleHost
	control   *ModuleHost
	files     *ModuleHost
	apply     *ModuleHost
	limiter   *rateLimiter
	handler   http.Handler
	http      *http.Server
}

// New creates the agent server. version is advertised in Info and health.
func New(cfg *config.Config, core Core, store *Store, version string, logger *slog.Logger) (*Server, error) {
	if cfg == nil || core == nil || store == nil {
		return nil, errors.New("agent server requires config, core, and store")
	}
	if logger == nil {
		logger = slog.Default()
	}
	server := &Server{
		cfg:     cfg,
		core:    core,
		store:   store,
		version: version,
		logger:  logger,
		limiter: newRateLimiter(20, 40),
	}
	if cfg.Agent.Modules {
		moduleEnv := []string{
			"NGINX_CONF_PATH=" + cfg.Nginx.ConfigPath,
			"NGINX_PID_PATH=" + cfg.Nginx.PIDPath,
			"NGINX_STUB_STATUS_URL=http://127.0.0.1:51820/stub_status",
			"NGINX_LOG_DIRS=" + strings.Join(cfg.Nginx.LogDirs, ","),
			"NGINX_ACCESS_LOG_PATH=" + cfg.Nginx.AccessLogPath,
			"NGINX_ERROR_LOG_PATH=" + cfg.Nginx.ErrorLogPath,
			"NGINX_CONFIG_DIR=" + cfg.Nginx.ConfigDir,
			"NGINX_SITES_AVAILABLE=" + cfg.Nginx.SitesAvailableDir,
			"NGINX_SITES_ENABLED=" + cfg.Nginx.SitesEnabledDir,
			"NGINX_STREAMS_AVAILABLE=" + cfg.Nginx.StreamsAvailableDir,
			"NGINX_STREAMS_ENABLED=" + cfg.Nginx.StreamsEnabledDir,
			"NGINX_SBIN_PATH=" + cfg.Nginx.SbinPath,
			"NGINX_UI_FILE_ROOTS=" + fileRoots(cfg.Nginx),
		}
		moduleHost, err := NewModuleHost(cfg.Node.DataDir, store, moduleEnv)
		if err != nil {
			return nil, err
		}
		duplexHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-terminal"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		logsHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-logs"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.modules = moduleHost
		server.duplex = duplexHost
		dnsHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-dns"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.logs = logsHost
		acmeHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-acme"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.dns = dnsHost
		rebootHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-reboot"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.acme = acmeHost
		selfcheckHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-selfcheck"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.reboot = rebootHost
		controlHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-control"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.selfcheck = selfcheckHost
		filesHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-files"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.control = controlHost
		applyHost, err := NewModuleHostWithRoot(filepath.Join(cfg.Node.DataDir, "modules-apply"), store, moduleEnv)
		if err != nil {
			return nil, err
		}
		server.files = filesHost
		server.apply = applyHost
	}
	server.verifier = &signing.Verifier{
		Store:        store,
		InstanceID:   store.InstanceID(),
		SharedSecret: cfg.Node.BootstrapSecret,
		BodyLimit:    cfg.Agent.MaxBodyBytes,
	}
	server.handler = server.routes()
	return server, nil
}

// Handler returns the HTTP handler, used by tests and by Serve.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Serve starts the listener. TLS is used when both files are configured.
func (s *Server) Serve() error {
	address := net.JoinHostPort(s.cfg.Server.Host, strconv.Itoa(s.cfg.Server.Port))
	s.http = &http.Server{
		Addr:              address,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      10 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	if s.cfg.TLS.CertFile != "" {
		s.logger.Info("agent listening with TLS", "address", address)
		return s.http.ListenAndServeTLS(s.cfg.TLS.CertFile, s.cfg.TLS.KeyFile)
	}
	s.logger.Warn("agent listening without TLS", "address", address)
	return s.http.ListenAndServe()
}

// Shutdown gracefully stops the listener.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+agentapi.PathHealth, s.handleHealth)

	// Runtime API: paired Ed25519 credentials only. The bootstrap secret is
	// accepted solely by the pairing endpoint.
	mux.Handle("GET "+agentapi.PathInfo, s.paired(http.HandlerFunc(s.handleInfo)))
	mux.Handle("GET "+agentapi.PathStatus, s.paired(http.HandlerFunc(s.handleStatus)))
	if !s.cfg.Agent.Modules {
		// Module-enabled agents use nginx-apply instead. Keep the legacy
		// endpoint only for compatibility/test hosts that have no module host.
		mux.Handle("POST "+agentapi.PathApply, s.paired(http.HandlerFunc(s.handleApply)))
	}
	if s.modules != nil {
		mux.Handle("GET "+agentapi.PathModules, s.paired(http.HandlerFunc(s.handleModules)))
		mux.Handle("POST "+agentapi.PathModuleInstall, s.paired(http.HandlerFunc(s.handleModuleInstall)))
		mux.Handle("POST "+agentapi.PathModuleDisable, s.paired(http.HandlerFunc(s.handleModuleDisable)))
		mux.Handle("POST "+agentapi.PathModuleCollect, s.paired(http.HandlerFunc(s.handleModuleCollect)))
		mux.Handle("GET "+agentapi.PathModuleWS, s.paired(http.HandlerFunc(s.handleModuleWS)))
		mux.Handle("POST "+agentapi.PathModuleAction, s.paired(http.HandlerFunc(s.handleModuleAction)))
		mux.Handle("POST "+agentapi.PathModuleRestart, s.paired(http.HandlerFunc(s.handleModuleRestart)))
		mux.Handle("POST "+agentapi.PathModuleRollback, s.paired(http.HandlerFunc(s.handleModuleRollback)))
	}

	// Pairing endpoints intentionally reuse the full-node wire contract.
	mux.Handle("POST "+agentapi.PathPairUpgrade, s.bootstrap(http.HandlerFunc(s.handlePair)))
	mux.Handle("POST "+fmt.Sprintf(agentapi.PathCredentialRotation, "{credential_id}"),
		s.paired(http.HandlerFunc(s.handleRotationBegin)))
	mux.Handle("POST "+fmt.Sprintf(agentapi.PathCredentialRotationOK, "{credential_id}"),
		s.paired(http.HandlerFunc(s.handleRotationConfirm)))

	return s.limit(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	agentapi.WriteData(w, http.StatusOK, agentapi.Health{Status: "ok", Version: s.version})
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	info, err := s.core.Info(r.Context())
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	info.InstanceID = s.store.InstanceID()
	info.AgentVersion = s.version
	if len(info.Capabilities) == 0 {
		info.Capabilities = agentapi.AllCapabilities()
	}
	if s.modules != nil {
		info.Capabilities = append(info.Capabilities, agentapi.CapabilityModules)
	}
	agentapi.WriteData(w, http.StatusOK, info)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.core.Status(r.Context())
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, status)
}

func (s *Server) handleApply(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ApplyRequest
	if err := decodeJSON(r.Body, s.cfg.Agent.MaxBodyBytes, &request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	if err := request.Validate(); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	result, err := s.core.Apply(r.Context(), &request)
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, result)
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	if strings.TrimSpace(s.cfg.Node.BootstrapSecret) == "" {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeUnauthorized, "pairing is disabled", nil)
		return
	}
	var request agentapi.PairRequest
	if err := decodeJSON(r.Body, s.cfg.Agent.MaxBodyBytes, &request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	if _, err := uuid.Parse(request.ControllerInstanceID); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid controller instance ID", nil)
		return
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(request.PublicKey)
	if err != nil || len(publicKey) != 32 {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid Ed25519 public key", nil)
		return
	}
	result, err := s.store.Pair(r.Context(), request.ControllerInstanceID, publicKey)
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	confirmation, err := signing.SignUpgradeConfirmation([]byte(s.cfg.Node.BootstrapSecret),
		request.ControllerInstanceID, publicKey, result.CredentialID, result.TargetInstanceID)
	if err != nil {
		agentapi.WriteError(w, http.StatusInternalServerError, agentapi.CodeInternal, err.Error(), nil)
		return
	}
	s.logger.Info("controller paired", "controller_instance_id", request.ControllerInstanceID,
		"credential_id", result.CredentialID)
	agentapi.WriteRaw(w, http.StatusOK, agentapi.PairResponse{
		CredentialID:     result.CredentialID,
		TargetInstanceID: result.TargetInstanceID,
		Confirmation:     confirmation,
	})
}

func (s *Server) handleRotationBegin(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFromContext(r.Context())
	if principal == nil || principal.CredentialID != r.PathValue("credential_id") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeUnauthorized, "credential does not own this rotation", nil)
		return
	}
	var request agentapi.RotationRequest
	if err := decodeJSON(r.Body, s.cfg.Agent.MaxBodyBytes, &request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(request.PublicKey)
	if err != nil || len(publicKey) != 32 {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid Ed25519 public key", nil)
		return
	}
	if err := s.store.BeginRotation(principal.CredentialID, publicKey); err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRotationConfirm(w http.ResponseWriter, r *http.Request) {
	principal, _ := principalFromContext(r.Context())
	if principal == nil || principal.CredentialID != r.PathValue("credential_id") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeUnauthorized, "credential does not own this rotation", nil)
		return
	}
	if err := s.store.ConfirmRotation(principal.CredentialID); err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// paired verifies a paired Ed25519 signature. A shared secret is rejected here
// so a leaked bootstrap secret cannot operate nginx directly.
func (s *Server) paired(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := s.verify(w, r, signing.AuthMethodPaired)
		if !ok {
			return
		}
		defer signing.CloseStagedBody(r)
		next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), principal)))
	})
}

// bootstrap authenticates the pairing endpoint with X-Node-Secret or a request
// signed with the bootstrap secret.
func (s *Server) bootstrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(s.cfg.Node.BootstrapSecret) == "" {
			agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeUnauthorized, "pairing is disabled", nil)
			return
		}
		if secret := strings.TrimSpace(r.Header.Get("X-Node-Secret")); secret != "" {
			expected := []byte(s.cfg.Node.BootstrapSecret)
			received := []byte(secret)
			if len(expected) != len(received) || subtle.ConstantTimeCompare(expected, received) != 1 {
				s.logger.Warn("pairing rejected", "remote", r.RemoteAddr, "reason", "bootstrap secret mismatch")
				agentapi.WriteError(w, http.StatusUnauthorized, agentapi.CodeUnauthorized, "bootstrap secret is invalid", nil)
				return
			}
			r.Header.Del("X-Node-Secret")
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get(signing.SignatureInputHeader) != "" {
			principal, err := s.verifier.VerifySharedSecretRequest(r, time.Now())
			if err != nil || principal.AuthMethod != signing.AuthMethodLegacy {
				s.logger.Warn("pairing rejected", "remote", r.RemoteAddr, "reason", "shared secret signature invalid")
				agentapi.WriteError(w, http.StatusUnauthorized, agentapi.CodeUnauthorized, "pairing authentication failed", nil)
				return
			}
			defer signing.CloseStagedBody(r)
			next.ServeHTTP(w, r)
			return
		}
		agentapi.WriteError(w, http.StatusUnauthorized, agentapi.CodeUnauthorized, "pairing authentication is required", nil)
	})
}

func (s *Server) verify(w http.ResponseWriter, r *http.Request, requiredMethod string) (*signing.Principal, bool) {
	principal, err := s.verifier.VerifyRequest(r)
	if err != nil {
		signing.CloseStagedBody(r)
		s.logger.Warn("agent request rejected", "remote", r.RemoteAddr, "path", r.URL.Path, "reason", err.Error())
		agentapi.WriteError(w, http.StatusUnauthorized, agentapi.CodeUnauthorized, "request authentication failed", nil)
		return nil, false
	}
	if requiredMethod != "" && principal.AuthMethod != requiredMethod {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeUnauthorized, "this endpoint requires a paired credential", nil)
		return nil, false
	}
	return principal, true
}

func (s *Server) limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.limiter.Allow(remoteHost(r)) {
			agentapi.WriteError(w, http.StatusTooManyRequests, agentapi.CodeRateLimited, "rate limit exceeded", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func decodeJSON(body io.Reader, limit int64, target any) error {
	if body == nil {
		return errors.New("request body is required")
	}
	if limit <= 0 {
		limit = 1 << 20
	}
	decoder := json.NewDecoder(io.LimitReader(body, limit))
	if err := decoder.Decode(target); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("request body is required")
		}
		return err
	}
	return nil
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) handleModules(w http.ResponseWriter, r *http.Request) {
	host := s.moduleHost(r.URL.Query().Get("name"))
	state := host.Status()
	state.Health = host.Health()
	agentapi.WriteData(w, http.StatusOK, state)
}

func (s *Server) handleModuleRollback(w http.ResponseWriter, r *http.Request) {
	host := s.moduleHost(r.URL.Query().Get("name"))
	state, err := host.Rollback(r.URL.Query().Get("name"))
	if err != nil {
		agentapi.WriteError(w, http.StatusConflict, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, state)
}

func (s *Server) handleModuleRestart(w http.ResponseWriter, r *http.Request) {
	host := s.moduleHost(r.URL.Query().Get("name"))
	host.StopWorker()
	agentapi.WriteData(w, http.StatusOK, host.Status())
}

func (s *Server) moduleHost(name string) *ModuleHost {
	switch name {
	case "nginx-terminal":
		return s.duplex
	case "nginx-log":
		return s.logs
	case "nginx-dns":
		return s.dns
	case "nginx-acme":
		return s.acme
	case "nginx-reboot":
		return s.reboot
	case "nginx-selfcheck":
		return s.selfcheck
	case "nginx-control":
		return s.control
	case "nginx-files":
		return s.files
	case "nginx-apply":
		return s.apply
	default:
		return s.modules
	}
}

func (s *Server) handleModuleInstall(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ModuleInstallRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid module request", nil)
		return
	}
	manifest, err := decodeModulePayload(request.Manifest)
	if err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid manifest encoding", nil)
		return
	}
	signature, err := decodeModulePayload(request.Signature)
	if err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid signature encoding", nil)
		return
	}
	artifact, err := decodeModulePayload(request.Artifact)
	if err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid artifact encoding", nil)
		return
	}
	var parsed agentapi.ModuleManifest
	_ = json.Unmarshal(manifest, &parsed)
	host := s.moduleHost(parsed.Name)
	if err := host.Install(r.Context(), manifest, signature, artifact); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, host.Status())
}

func (s *Server) handleModuleDisable(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ModuleDisableRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid module request", nil)
		return
	}
	host := s.moduleHost(request.Name)
	if err := host.Disable(request.Name); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, host.Status())
}

func (s *Server) handleModuleCollect(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ModuleCollectRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid collect request", nil)
		return
	}
	if !s.modules.Permission("collect") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest, "module lacks the collect permission", nil)
		return
	}
	result, err := s.modules.Collect(r.Context(), request)
	if err != nil {
		agentapi.WriteError(w, http.StatusConflict, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, result)
}

func (s *Server) handleModuleAction(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ModuleActionRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid action request", nil)
		return
	}
	host := s.moduleHost(request.Module)
	if request.Sensitive && !host.Permission("secrets") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest, "module lacks the secrets permission", nil)
		return
	}
	if !host.Permission("action") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest, "module lacks the action permission", nil)
		return
	}
	if request.Sensitive {
		s.logger.Info("sensitive module action", "module", request.Module, "action", request.Action)
	}
	result, err := host.RunAction(r.Context(), request.Action, request.Params)
	if err != nil {
		agentapi.WriteError(w, http.StatusBadGateway, agentapi.CodeInternal, err.Error(), nil)
		return
	}
	if !json.Valid(result) {
		agentapi.WriteError(w, http.StatusBadGateway, agentapi.CodeInternal, "module returned invalid JSON", nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, json.RawMessage(result))
}

func (s *Server) handleModuleWS(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("module"))
	if name == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "module is required", nil)
		return
	}
	if !s.duplex.Permission("websocket") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest, "module lacks the websocket permission", nil)
		return
	}
	entry, err := s.duplex.Executable(name)
	if err != nil {
		agentapi.WriteError(w, http.StatusConflict, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()

	cmd := exec.Command(entry)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	if err := cmd.Start(); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 32<<10)
		for {
			n, readErr := stdout.Read(buf)
			if n > 0 {
				_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := ws.WriteMessage(websocket.TextMessage, buf[:n]); err != nil {
					return
				}
			}
			if readErr != nil {
				return
			}
		}
	}()
	for {
		_, message, readErr := ws.ReadMessage()
		if readErr != nil {
			break
		}
		if _, err := stdin.Write(append(message, '\n')); err != nil {
			break
		}
	}
	_ = stdin.Close()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	<-done
}

func fileRoots(cfg config.Nginx) string {
	roots := []string{}
	if cfg.ConfigDir != "" {
		roots = append(roots, cfg.ConfigDir)
	} else if cfg.ConfigPath != "" {
		roots = append(roots, filepath.Dir(cfg.ConfigPath))
	}
	roots = append(roots, cfg.LogDirs...)
	roots = append(roots, cfg.CertDirs...)
	return strings.Join(roots, ",")
}
