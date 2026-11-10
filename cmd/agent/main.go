// Command agent runs the minimal nginx-ui edge: an authenticated HTTP endpoint
// backed by the embedded runtime core. It has no database and no web UI.
//
// Build it with "-tags=unembed,agent": the agent tag selects the slim,
// Gin-free variants of the shared packages and keeps controller-only router
// and response helpers out of the binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agent"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/config"
	"github.com/0xJacky/Nginx-UI/internal/runtimecore/nginxc"
)

// version is set with -ldflags "-X main.version=...".
var version = "dev"

// Compile-time check that the embedded runtime core satisfies the agent edge.
var _ agent.Core = (*runtimecore.Core)(nil)

func main() {
	configPath := flag.String("config", config.DefaultConfigPath, "path to agent.ini")
	showVersion := flag.Bool("version", false, "print the agent version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}

	logger := newLogger("release")
	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("load agent config", "error", err, "path", *configPath)
		os.Exit(1)
	}
	if strings.EqualFold(cfg.Server.RunMode, "debug") {
		logger = newLogger("debug")
	}

	store, err := agent.OpenStore(cfg.Node.DataDir, cfg.Node.InstanceID)
	if err != nil {
		logger.Error("open agent state", "error", err, "data_dir", cfg.Node.DataDir)
		os.Exit(1)
	}

	core, err := runtimecore.New(runtimecore.Config{
		Nginx: nginxc.Config{
			SbinPath:            cfg.Nginx.SbinPath,
			ConfigDir:           cfg.Nginx.ConfigDir,
			ConfigPath:          cfg.Nginx.ConfigPath,
			PIDPath:             cfg.Nginx.PIDPath,
			AccessLogPath:       cfg.Nginx.AccessLogPath,
			ErrorLogPath:        cfg.Nginx.ErrorLogPath,
			SitesAvailableDir:   cfg.Nginx.SitesAvailableDir,
			SitesEnabledDir:     cfg.Nginx.SitesEnabledDir,
			StreamsAvailableDir: cfg.Nginx.StreamsAvailableDir,
			StreamsEnabledDir:   cfg.Nginx.StreamsEnabledDir,
			MaintenanceDir:      cfg.Nginx.MaintenanceDir,
			CertDirs:            cfg.Nginx.CertDirs,
			LogDirs:             cfg.Nginx.LogDirs,
			CommandTimeout:      cfg.Nginx.CommandTimeout,
			RestartStrategy:     cfg.Nginx.RestartStrategy,
		},
		DataDir:        cfg.Node.DataDir,
		LogDirs:        cfg.Nginx.LogDirs,
		CertDirs:       cfg.Nginx.CertDirs,
		MaintenanceDir: cfg.Nginx.MaintenanceDir,
		RuntimeVersion: version,
		Logger:         logger,
	})
	if err != nil {
		logger.Error("create runtime core", "error", err)
		os.Exit(1)
	}

	server, err := agent.New(cfg, core, store, version, logger)
	if err != nil {
		logger.Error("create agent server", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve()
	}()

	logger.Info("agent started",
		"instance_id", store.InstanceID(),
		"address", fmt.Sprintf("%s:%d", cfg.Server.Host, cfg.Server.Port),
		"data_dir", cfg.Node.DataDir,
		"version", version,
	)

	select {
	case <-ctx.Done():
		logger.Info("agent shutting down")
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("agent stopped", "error", err)
			os.Exit(1)
		}
		return
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("agent shutdown", "error", err)
	}
}

func newLogger(level string) *slog.Logger {
	options := &slog.HandlerOptions{Level: slog.LevelInfo}
	if level == "debug" {
		options.Level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(os.Stderr, options))
}
