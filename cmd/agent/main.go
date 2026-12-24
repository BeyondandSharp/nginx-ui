// Command agent is the standalone Nginx UI agent.
//
// It receives configuration and certificates from a controller, writes them to
// the local nginx installation and reloads nginx. It keeps no database, no user
// accounts and no controller features, so the binary stays a few megabytes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type server struct {
	cfg       *agentConfig
	store     *credentialStore
	certs     *certStore
	auth      *authenticator
	nginx     *nginxController
	applyMu   sync.Mutex
	startedAt time.Time

	// instanceID is regenerated on every start; /healthz and
	// /api/upgrade/current expose it so the controller can prove the service
	// actually restarted.
	instanceID   string
	instanceOnce sync.Once

	// upgradeMgr is created lazily so handlers work in tests that construct a
	// server literal.
	upgradeOnce sync.Once
	upgradeMgr  *upgradeManager

	// applyLockTimeout bounds how long a files/apply request waits for the
	// write lock. Zero uses the default (30s); tests shorten it.
	applyLockTimeout time.Duration

	// analytic is the 1-second dashboard recorder. main starts it; the
	// lazy accessor only exists so tests can use the handlers without a
	// background goroutine.
	analytic     *analyticRecorder
	analyticOnce sync.Once
}

// testFailAfterStartup is set by the agenttestfail build tag. It lets the test
// build behave like a binary that can answer --version but crashes on startup,
// which is exactly what the rollback tests need.
var testFailAfterStartup func()

// agentRuntime owns the parts of the running agent that graceful shutdown
// stops. Both a console signal (SIGINT/SIGTERM) and the Windows service Stop
// and Shutdown controls call stop, which is idempotent.
type agentRuntime struct {
	logger        *log.Logger
	httpServer    *http.Server
	stopRecording context.CancelFunc
	stopOnce      sync.Once
}

func (r *agentRuntime) stop() {
	r.stopOnce.Do(func() {
		r.logger.Print("shutting down")
		r.stopRecording()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := r.httpServer.Shutdown(ctx); err != nil {
			r.logger.Printf("shutdown: %v", err)
		}
	})
}

// newAgentLogger returns the logger for the agent. A Windows service has no
// console, so service mode writes to <data dir>\nginx-ui-agent.log (append);
// console mode keeps logging to stderr.
func newAgentLogger(confPath string, serviceMode bool) (*log.Logger, func()) {
	if serviceMode {
		if logger, closeLog := newServiceLogger(confPath); logger != nil {
			return logger, closeLog
		}
	}
	return log.New(os.Stderr, "agent: ", log.LstdFlags), func() {}
}

func main() {
	// The watchdog subcommand is dispatched before flag parsing: it takes its
	// own flags after the subcommand name.
	if len(os.Args) > 1 && os.Args[1] == upgradeWatchdogSubcommand {
		os.Exit(runUpgradeWatchdog(os.Args[2:], os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == serviceSubcommand {
		os.Exit(runServiceCommand(os.Args[2:], os.Stdout, os.Stderr))
	}

	var confPath string
	var showVersion bool
	flag.StringVar(&confPath, "config", "app.ini", "configuration file path")
	flag.BoolVar(&showVersion, "version", false, "print the agent version and exit")
	flag.Parse()

	if showVersion {
		fmt.Println("nginx-ui-agent", agentVersion())
		return
	}

	if testFailAfterStartup != nil {
		testFailAfterStartup()
	}

	serviceMode := isWindowsService()
	logger, closeLog := newAgentLogger(confPath, serviceMode)
	defer closeLog()

	cfg, err := loadConfig(confPath)
	if err != nil {
		logger.Fatalf("load configuration: %v", err)
	}
	enforceServiceRestartGuard(logger, cfg)
	warnMissingServiceCommands(logger, cfg)
	if err := ensureNodeIdentity(cfg); err != nil {
		logger.Fatalf("prepare node identity: %v", err)
	}

	store, err := openCredentialStore(dataDirFile(cfg, "agent-credentials.json"))
	if err != nil {
		logger.Fatalf("open credential store: %v", err)
	}

	certs, err := openCertStore(dataDirFile(cfg, "agent-certs.json"))
	if err != nil {
		logger.Fatalf("open certificate store: %v", err)
	}

	srv := &server{
		cfg:       cfg,
		store:     store,
		certs:     certs,
		auth:      newAuthenticator(cfg, store),
		nginx:     newNginxController(cfg),
		analytic:  newAnalyticRecorder(),
		startedAt: time.Now(),
	}
	if id, err := newUUID(); err == nil {
		srv.instanceID = id
	}
	srv.upgradeManager().reconcileBoot(logger, agentVersion())

	recordCtx, stopRecording := context.WithCancel(context.Background())
	defer stopRecording()
	go srv.analytic.run(recordCtx)

	address := net.JoinHostPort(cfg.ServerHost, strconv.Itoa(cfg.ServerPort))
	httpServer := &http.Server{
		Addr:              address,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 30 * time.Second,
	}

	shutdown := make(chan os.Signal, 1)
	signal.Notify(shutdown, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		logger.Printf("listening on %s (config %s)", address, cfg.ConfPath)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Fatalf("listen: %v", err)
		}
	}()

	agent := &agentRuntime{
		logger:        logger,
		httpServer:    httpServer,
		stopRecording: stopRecording,
	}
	if serviceMode {
		if err := runAgentAsService(agent); err != nil {
			logger.Printf("service: %v", err)
			os.Exit(1)
		}
		return
	}

	<-shutdown
	agent.stop()
}

// warnMissingServiceCommands prints a prominent warning when nginx is managed
// by an init script but the agent has no reload/restart command to call. The
// agent keeps running: the warning only says that reload would fall back to the
// bundled nginx control paths, which are wrong when procd owns the process.
func warnMissingServiceCommands(logger *log.Logger, cfg *agentConfig) {
	if runtime.GOOS != "linux" {
		return
	}
	if _, err := os.Stat("/etc/init.d/nginx"); err != nil {
		return
	}
	var missing []string
	if strings.TrimSpace(cfg.NginxReloadCmd) == "" {
		missing = append(missing, "ReloadCmd")
	}
	if strings.TrimSpace(cfg.NginxRestartCmd) == "" {
		missing = append(missing, "RestartCmd")
	}
	if len(missing) == 0 {
		return
	}
	logger.Printf("================================================================")
	logger.Printf("WARNING: /etc/init.d/nginx exists but %s is empty in %s.",
		strings.Join(missing, " and "), cfg.ConfPath)
	logger.Printf("WARNING: nginx is managed by procd; without these commands the")
	logger.Printf("WARNING: agent cannot reload or restart it reliably. Set")
	logger.Printf("WARNING:   [nginx] ReloadCmd = /etc/init.d/nginx reload")
	logger.Printf("WARNING:   [nginx] RestartCmd = /etc/init.d/nginx restart")
	logger.Printf("================================================================")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if payload == nil {
		return
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func jsonMarshal(value any) ([]byte, error) {
	return json.Marshal(value)
}

func executablePath() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// instanceIDValue returns this process's boot identifier, generating one on
// first use if main did not (tests construct server literals directly).
func (s *server) instanceIDValue() string {
	s.instanceOnce.Do(func() {
		if s.instanceID != "" {
			return
		}
		if id, err := newUUID(); err == nil {
			s.instanceID = id
		}
	})
	return s.instanceID
}

// upgradeManager returns the lazily created upgrade state machine.
func (s *server) upgradeManager() *upgradeManager {
	s.upgradeOnce.Do(func() {
		s.upgradeMgr = newUpgradeManager(s.cfg)
	})
	return s.upgradeMgr
}
