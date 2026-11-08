// Command nginx-log-store-module is the resident log-store service. It owns
// the nginx log parser, indexer, searcher, analytics service and incremental
// indexing scheduler, and it serves the log-management HTTP API from the same
// process over the daemon unix socket.
//
// The core starts one instance when the module is installed and enabled, waits
// for the socket, and stops it with SIGTERM on disable, uninstall or shutdown.
// The log streaming WebSocket and the public geo boundary route stay in the
// core: the first tails files through the core nginx file access layer, and the
// second is an unauthenticated static map download.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/0xJacky/Nginx-UI/internal/modules/logstore/moduleapi"
	"github.com/uozi-tech/cosy/logger"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "log-store daemon:", err)
		os.Exit(1)
	}
}

func run() error {
	// The daemon's stdout is discarded by the host and its stderr is teed to
	// the core log. Redirect stdout so the linked packages' debug output stays
	// visible instead of being dropped.
	os.Stdout = os.Stderr
	logger.Init("release")

	// The host exports the socket it is waiting on. Without it the process has
	// no contract to serve, so fail loudly instead of running idle.
	socket := os.Getenv(moduleapi.SocketEnv)
	if socket == "" {
		return fmt.Errorf("%s is not set", moduleapi.SocketEnv)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	server, err := moduleapi.NewFromEnv()
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	defer func() {
		if err := server.Close(); err != nil {
			logger.Warnf("Log-store daemon shutdown: %v", err)
		}
	}()

	logger.Infof("Log-store daemon serving %s (module %s)",
		socket, os.Getenv("NGINX_UI_MODULE_NAME"))
	if err := server.ListenAndServe(ctx, socket); err != nil {
		return err
	}
	logger.Info("Log-store daemon stopped")
	return nil
}
