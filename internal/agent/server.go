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
	"unicode/utf8"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/nodeauth/signing"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/config"
	"github.com/0xJacky/Nginx-UI/internal/storagehost"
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
	ScanInventory(ctx context.Context) (agentapi.Inventory, error)
	ReadLogs(ctx context.Context, path string, offset int64, limit int) (agentapi.LogPage, error)
	TailLogs(ctx context.Context, path string, writer io.Writer, follow bool) error
	Journal(ctx context.Context) (agentapi.Journal, error)
}

// Server is the agent HTTP edge.
type Server struct {
	cfg      *config.Config
	core     Core
	store    *Store
	verifier *signing.Verifier
	logger   *slog.Logger
	version  string
	modules  *coremodules.Host
	storage  *storagehost.Manager
	limiter  *rateLimiter
	handler  http.Handler
	http     *http.Server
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
		storageManager := storagehost.New(filepath.Join(cfg.Node.DataDir, "module-data"))
		moduleHost, err := coremodules.New(coremodules.Config{
			Root:     filepath.Join(cfg.Node.DataDir, "modules"),
			DataRoot: filepath.Join(cfg.Node.DataDir, "module-data"),
			Env: []string{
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
			},
			Verify:   server.verifyModuleSignature,
			ExtraEnv: storageManager.EnvFor,
		})
		if err != nil {
			return nil, err
		}
		// The files module replaced these two artifacts; removing their
		// left-over state keeps the registry free of dead entries.
		for _, legacy := range []string{"nginx-files", "nginx-apply", "nginx-performance", "nginx-log", "nginx-acme", "nginx-dns", "nginx-terminal", "nginx-selfcheck"} {
			_ = moduleHost.Disable(legacy)
		}
		server.modules = moduleHost
		server.storage = storageManager
		for _, state := range moduleHost.List() {
			server.ensureStorageProvider(state)
		}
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
	// Nginx basic functions stay in the core so an operator can always test,
	// reload or restart nginx, even when every optional module is uninstalled.
	mux.Handle("POST "+agentapi.PathNginxTest, s.paired(http.HandlerFunc(s.handleNginxTest)))
	mux.Handle("POST "+agentapi.PathNginxReload, s.paired(http.HandlerFunc(s.handleNginxReload)))
	mux.Handle("POST "+agentapi.PathNginxRestart, s.paired(http.HandlerFunc(s.handleNginxRestart)))
	mux.Handle("GET "+agentapi.PathOperations, s.paired(http.HandlerFunc(s.handleNginxOperation)))
	mux.Handle("GET "+agentapi.PathInventory, s.paired(http.HandlerFunc(s.handleInventory)))
	mux.Handle("GET "+agentapi.PathFilesRead, s.paired(http.HandlerFunc(s.handleFileRead)))
	mux.Handle("GET "+agentapi.PathFilesStat, s.paired(http.HandlerFunc(s.handleFileStat)))
	mux.Handle("GET "+agentapi.PathFilesList, s.paired(http.HandlerFunc(s.handleFileList)))
	if !s.cfg.Agent.Modules {
		// Module-enabled agents use the files module instead. Keep the legacy
		// endpoint only for compatibility/test hosts that have no module host.
		mux.Handle("POST "+agentapi.PathApply, s.paired(http.HandlerFunc(s.handleApply)))
	}
	if s.modules != nil {
		mux.Handle("GET "+agentapi.PathModules, s.paired(http.HandlerFunc(s.handleModules)))
		mux.Handle("POST "+agentapi.PathModuleInstall, s.paired(http.HandlerFunc(s.handleModuleInstall)))
		mux.Handle("POST "+agentapi.PathModuleDisable, s.paired(http.HandlerFunc(s.handleModuleDisable)))
		mux.Handle("POST "+agentapi.PathModuleUninstall, s.paired(http.HandlerFunc(s.handleModuleUninstall)))
		mux.Handle("POST "+agentapi.PathModuleCollect, s.paired(http.HandlerFunc(s.handleModuleCollect)))
		mux.Handle("GET "+agentapi.PathModuleWS, s.paired(http.HandlerFunc(s.handleModuleWS)))
		mux.Handle("POST "+agentapi.PathModuleAction, s.paired(http.HandlerFunc(s.handleModuleAction)))
		mux.Handle("POST "+agentapi.PathModuleRestart, s.paired(http.HandlerFunc(s.handleModuleRestart)))
		mux.Handle("POST "+agentapi.PathModuleRollback, s.paired(http.HandlerFunc(s.handleModuleRollback)))
		mux.Handle("GET "+agentapi.PathModuleSettings, s.paired(http.HandlerFunc(s.handleModuleSettingsGet)))
		mux.Handle("PUT "+agentapi.PathModuleSettings, s.paired(http.HandlerFunc(s.handleModuleSettingsPut)))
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

func (s *Server) handleInventory(w http.ResponseWriter, r *http.Request) {
	inventory, err := s.core.ScanInventory(r.Context())
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, inventory)
}

func (s *Server) handleFileRead(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "path is required", nil)
		return
	}
	payload, err := s.core.ReadFile(r.Context(), path)
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, payload)
}

func (s *Server) handleFileStat(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "path is required", nil)
		return
	}
	entry, err := s.core.StatFile(r.Context(), path)
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, entry)
}

func (s *Server) handleFileList(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("dir")
	if dir == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "dir is required", nil)
		return
	}
	entries, err := s.core.ListFiles(r.Context(), dir)
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, entries)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.core.Status(r.Context())
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, status)
}

func (s *Server) handleNginxTest(w http.ResponseWriter, r *http.Request) {
	result, err := s.core.Test(r.Context())
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, result)
}

func (s *Server) handleNginxReload(w http.ResponseWriter, r *http.Request) {
	result, err := s.core.Reload(r.Context())
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, result)
}

func (s *Server) handleNginxRestart(w http.ResponseWriter, r *http.Request) {
	operation, err := s.core.Restart(r.Context())
	if err != nil {
		agentapi.WriteCodedError(w, err)
		return
	}
	agentapi.WriteData(w, http.StatusOK, operation)
}

func (s *Server) handleNginxOperation(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "operation id is required", nil)
		return
	}
	operation, ok := s.core.Operation(r.Context(), id)
	if !ok {
		agentapi.WriteError(w, http.StatusNotFound, agentapi.CodeNotFound, "operation not found", nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, operation)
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
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = collectorapi.ModuleName
	}
	state, _ := s.modules.Status(name)
	agentapi.WriteData(w, http.StatusOK, state)
}

func (s *Server) handleModuleRollback(w http.ResponseWriter, r *http.Request) {
	state, err := s.modules.Rollback(r.URL.Query().Get("name"))
	if err != nil {
		agentapi.WriteError(w, http.StatusConflict, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, state)
}

func (s *Server) handleModuleRestart(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	s.modules.RestartWorker(name)
	state, _ := s.modules.Status(name)
	agentapi.WriteData(w, http.StatusOK, state)
}

func (s *Server) handleModuleSettingsGet(w http.ResponseWriter, r *http.Request) {
	if s.modules == nil {
		agentapi.WriteError(w, http.StatusConflict, agentapi.CodeUnsupported, "module host is disabled", nil)
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "module is required", nil)
		return
	}
	settings, values, ok := s.modules.ModuleSettings(name)
	if !ok {
		agentapi.WriteError(w, http.StatusNotFound, agentapi.CodeNotFound, "module not found", nil)
		return
	}
	agentapi.WriteData(w, http.StatusOK, agentapi.ModuleSettingsPayload{Settings: settings, Values: values})
}

func (s *Server) handleModuleSettingsPut(w http.ResponseWriter, r *http.Request) {
	if s.modules == nil {
		agentapi.WriteError(w, http.StatusConflict, agentapi.CodeUnsupported, "module host is disabled", nil)
		return
	}
	var request agentapi.ModuleSettingsRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid settings request", nil)
		return
	}
	if strings.TrimSpace(request.Name) == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "module is required", nil)
		return
	}
	if err := s.modules.SetModuleSettings(request.Name, request.Values); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	settings, values, _ := s.modules.ModuleSettings(request.Name)
	agentapi.WriteData(w, http.StatusOK, agentapi.ModuleSettingsPayload{Settings: settings, Values: values})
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
	state, err := s.modules.Install(r.Context(), manifest, signature, artifact)
	if err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	s.ensureStorageProvider(state)
	agentapi.WriteData(w, http.StatusOK, state)
}

func (s *Server) handleModuleDisable(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ModuleDisableRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid module request", nil)
		return
	}
	if err := s.modules.SetEnabled(request.Name, false); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	s.removeStorageProvider(request.Name)
	state, _ := s.modules.Status(request.Name)
	agentapi.WriteData(w, http.StatusOK, state)
}

// handleModuleUninstall removes the module files. Disabling keeps them so the
// module can be re-enabled without a download.
func (s *Server) handleModuleUninstall(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ModuleDisableRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid module request", nil)
		return
	}
	removed, err := s.modules.Uninstall(request.Name, request.Cascade)
	if err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, err.Error(), nil)
		return
	}
	for _, name := range removed {
		s.removeStorageProvider(name)
	}
	state, _ := s.modules.Status(request.Name)
	agentapi.WriteData(w, http.StatusOK, state)
}

// ensureStorageProvider registers the file provider of a provider module.
func (s *Server) ensureStorageProvider(state agentapi.ModuleState) {
	if s.storage == nil || !state.Installed || !state.Enabled {
		return
	}
	_ = s.storage.EnsureProvider(storagehost.ManifestFromState(state))
}

// removeStorageProvider unregisters the provider of a disabled or removed
// module; its data directory stays on disk.
func (s *Server) removeStorageProvider(name string) {
	if s.storage != nil {
		s.storage.RemoveProvider(name)
	}
}

func (s *Server) handleModuleCollect(w http.ResponseWriter, r *http.Request) {
	var request agentapi.ModuleCollectRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "invalid collect request", nil)
		return
	}
	if !s.modules.Permission(collectorapi.ModuleName, "collect") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest, "module lacks the collect permission", nil)
		return
	}
	result, err := s.modules.Collect(r.Context(), collectorapi.ModuleName, request)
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
	if request.Sensitive && !s.modules.Permission(request.Module, "secrets") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest, "module lacks the secrets permission", nil)
		return
	}
	// A module that only serves HTTP pages declares "http" instead of "action".
	required := "action"
	if request.Action == "http" {
		required = "http"
	}
	if !s.modules.Permission(request.Module, required) {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest,
			"module lacks the "+required+" permission", nil)
		return
	}
	if request.Sensitive {
		s.logger.Info("sensitive module action", "module", request.Module, "action", request.Action)
	}
	result, err := s.modules.RunAction(r.Context(), request.Module, request.Action, request.Params)
	if err != nil {
		agentapi.WriteError(w, http.StatusBadGateway, agentapi.CodeInternal, err.Error(), nil)
		return
	}
	if !json.Valid(result) {
		if request.Action != "http" {
			agentapi.WriteError(w, http.StatusBadGateway, agentapi.CodeInternal, "module returned invalid JSON", nil)
			return
		}
		envelope, encodeErr := encodeRawHTTPResult(result)
		if encodeErr != nil {
			agentapi.WriteError(w, http.StatusBadGateway, agentapi.CodeInternal, encodeErr.Error(), nil)
			return
		}
		result = envelope
	}
	agentapi.WriteData(w, http.StatusOK, json.RawMessage(result))
}

// encodeRawHTTPResult wraps a non-JSON module page in the typed envelope the
// controller writes back to the browser. A module HTTP action may return a raw
// body; the wire protocol itself is always JSON.
func encodeRawHTTPResult(payload []byte) ([]byte, error) {
	envelope := modulehttp.Envelope{
		Status:      http.StatusOK,
		ContentType: "text/plain; charset=utf-8",
		Body:        string(payload),
	}
	if !utf8.Valid(payload) {
		envelope.ContentType = "application/octet-stream"
		envelope.Body = base64.StdEncoding.EncodeToString(payload)
		envelope.Base64 = true
	}
	return json.Marshal(envelope)
}

func (s *Server) handleModuleWS(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("module"))
	if name == "" {
		agentapi.WriteError(w, http.StatusBadRequest, agentapi.CodeInvalidRequest, "module is required", nil)
		return
	}
	if !s.modules.Permission(name, "websocket") {
		agentapi.WriteError(w, http.StatusForbidden, agentapi.CodeInvalidRequest, "module lacks the websocket permission", nil)
		return
	}
	entry, err := s.modules.Executable(name)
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
