package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentmode"
	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/cmd"
	"github.com/0xJacky/Nginx-UI/internal/process"

	"code.pfad.fr/risefront"
	"github.com/0xJacky/Nginx-UI/internal/kernel"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/migrate"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/router"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
	cKernel "github.com/uozi-tech/cosy/kernel"
	"github.com/uozi-tech/cosy/logger"
	cRouter "github.com/uozi-tech/cosy/router"
	cSettings "github.com/uozi-tech/cosy/settings"
)

const (
	// shutdownDrainCap bounds how long the HTTP servers may take to drain
	// in-flight requests. The configured budget defaults to 15s
	// (settings.ServerSettings.ShutdownTimeout); using all of it would leave
	// no room before the OpenRC unit's retry="TERM/15/KILL/5" sends SIGKILL.
	// Capping the drain keeps the whole stop sequence (drain plus
	// shutdownExitGuard) under 10s.
	shutdownDrainCap = 6 * time.Second
	// shutdownExitGuard is the last-resort delay after the drain and the
	// hijacked-connection close before the process exits on its own.
	shutdownExitGuard = 2 * time.Second
)

// hijackedConns tracks connections (WebSockets in practice) that handlers took
// over from the HTTP server. The risefront Run callback closes them when the
// process is terminating: net/http's Shutdown never closes hijacked
// connections, and risefront's parent waits for every forwarded connection
// before it returns, so an open WebSocket would keep the process alive until
// the supervisor escalated to SIGKILL.
var hijackedConns = kernel.NewHijackedConnTracker()

func Program(ctx context.Context, confPath string) func(l []net.Listener) error {
	return func(l []net.Listener) error {
		listener := process.NewLifecycleListener(l[0])
		programCtx, programCancel := context.WithCancel(ctx)
		defer programCancel()

		cosy.RegisterMigrationsBeforeAutoMigrate(migrate.BeforeAutoMigrate)

		cosy.RegisterModels(model.GenerateAllModel()...)

		cosy.RegisterMigration(migrate.Migrations)

		cosy.RegisterInitFunc(func() {
			defer kernel.RecoverWithLocalPanicLog()

			kernel.Boot(programCtx)
			if agentmode.Enabled() {
				router.InitAgentRouter()
				return
			}
			router.InitRouter()
		})

		// Initialize settings package
		settings.Init(confPath)

		// An agent authenticates controllers with the node secret and never
		// serves the install wizard; kernel.skipInstall generates that secret.
		if agentmode.Enabled() {
			settings.NodeSettings.SkipInstallation = true
		}

		// Set gin mode
		gin.SetMode(cSettings.ServerSettings.RunMode)

		// Initialize logger package
		logger.Init(cSettings.ServerSettings.RunMode)
		defer logger.Sync()
		defer logger.Info("Server exited")

		// Gin router initialization
		cRouter.Init()

		// Kernel boot
		cKernel.Boot(programCtx)

		// Get the HTTP handler from Cosy router. Plugin package uploads are
		// far larger than the request body cap, see middleware.LargeUploads.
		handler := middleware.LargeUploads(cRouter.GetEngine())

		// Configure TLS if HTTPS is enabled
		var tlsConfig *tls.Config
		if cSettings.ServerSettings.EnableHTTPS {
			// Load TLS certificate
			err := cert.LoadServerTLSCertificate()
			if err != nil {
				logger.Fatalf("Failed to load TLS certificate: %v", err)
				return err
			}

			// Configure ALPN protocols based on settings
			// Protocol negotiation priority is fixed: h3 -> h2 -> h1
			var nextProtos []string
			if cSettings.ServerSettings.EnableH3 {
				nextProtos = append(nextProtos, "h3")
			}
			if cSettings.ServerSettings.EnableH2 {
				nextProtos = append(nextProtos, "h2")
			}
			// HTTP/1.1 is always supported as fallback
			nextProtos = append(nextProtos, "http/1.1")

			tlsConfig = &tls.Config{
				GetCertificate: func(clientHello *tls.ClientHelloInfo) (*tls.Certificate, error) {
					return cert.GetServerTLSCertificate()
				},
				MinVersion: tls.VersionTLS12,
				NextProtos: nextProtos,
			}
		}

		// Create and initialize the server factory. The handler wrapper
		// remembers hijacked connections so a terminating process can close
		// them; see closeHijackedOnTermination.
		serverFactory := cKernel.NewServerFactory(hijackedConns.Handler(handler), tlsConfig)
		if err := serverFactory.Initialize(); err != nil {
			logger.Fatalf("Failed to initialize server factory: %v", err)
			return err
		}

		// Shutdown runs at most once. The shutdown handler goroutine below and
		// the main path both react to the same cancellation, and a second
		// Shutdown would see the factory already stopped and silently skip the
		// drain. The context is fresh on purpose: programCtx is already
		// cancelled here, and passing it would make http.Server.Shutdown return
		// immediately without draining anything.
		var shutdownOnce sync.Once
		shutdown := func() {
			shutdownOnce.Do(func() {
				logger.Info("Shutting down servers...")
				drain := cSettings.ServerSettings.ShutdownTimeout()
				if drain > shutdownDrainCap {
					logger.Infof("Capping the %s graceful-shutdown drain at %s", drain, shutdownDrainCap)
					drain = shutdownDrainCap
				}
				shutdownCtx, cancel := context.WithTimeout(context.Background(), drain)
				defer cancel()
				if err := serverFactory.Shutdown(shutdownCtx); err != nil {
					switch {
					case errors.Is(err, context.DeadlineExceeded):
						logger.Warnf("Graceful shutdown drain timed out after %s", drain)
					case kernel.IsUnknownServerListenError(err):
						logger.Errorf("Error during server shutdown: %v", err)
					}
				}
			})
		}

		go func() {
			logger.Info("Started graceful shutdown handler goroutine")
			// Wait for context cancellation
			<-programCtx.Done()

			// Graceful shutdown
			shutdown()
			logger.Info("Graceful shutdown handler goroutine completed")
		}()

		// Start the servers
		if err := serverFactory.Start(programCtx, listener); err != nil {
			logger.Fatalf("Failed to start servers: %v", err)
			return err
		}

		select {
		case <-programCtx.Done():
		case <-listener.Done():
			logger.Info("Listener closed during process handover, stopping program services")
			programCancel()
		}

		// Graceful shutdown
		shutdown()

		return nil
	}
}

// closeHijackedOnTermination releases the connections a handler took over once
// the process is terminating. It keys on the signal context (mainCtx), not on
// the program context: risefront.Restart() cancels the program context while
// this process stays alive as the connection proxy for its successor, so the
// existing WebSocket connections must keep being served during a handover.
func closeHijackedOnTermination(signalCtx context.Context, tracker *kernel.HijackedConnTracker) bool {
	if tracker == nil || signalCtx.Err() == nil {
		return false
	}
	tracker.CloseAll()
	return true
}

// armShutdownExitGuard force-exits the process when the risefront parent is
// still waiting for a non-hijacked connection after the drain budget was spent
// (an in-flight request that outlives it, for example). The supervisor would
// escalate to SIGKILL at its own deadline; exiting first keeps the stop
// bounded and logs why the graceful path did not finish.
func armShutdownExitGuard() {
	time.AfterFunc(shutdownExitGuard, func() {
		logger.Warn("Graceful shutdown exceeded its budget, forcing process exit")
		logger.Sync()
		os.Exit(0)
	})
}

//go:generate go generate ./cmd/...
func main() {
	appCmd := cmd.NewAppCmd()

	confPath := appCmd.String("config")
	settings.Init(confPath)

	configuredNetwork, configuredAddress, err := settings.ListenerSettings.Address(*cSettings.ServerSettings)
	if err != nil {
		logger.Fatalf("Invalid listener configuration: %v", err)
		return
	}
	// After a graceful restart the parent process keeps the public listener,
	// so a child must follow the parent's transport even if app.ini changed.
	network, address, firstProcess, listenerChanged := process.ResolveActiveListener(configuredNetwork, configuredAddress)
	if listenerChanged {
		logger.Warnf("Listener configuration changed to %s %s, but the running parent keeps %s %s; stop and start Nginx UI to apply the new listener",
			configuredNetwork, configuredAddress, network, address)
	}
	socketMode, _ := settings.ListenerSettings.Mode()
	if firstProcess && network == "unix" {
		if err := process.PrepareUnixSocket(address); err != nil {
			logger.Fatalf("Prepare listener socket: %v", err)
			return
		}
	}
	process.ConfigureProxyProtocol(network)

	mainCtx, mainCancel := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer mainCancel()

	pidPath := appCmd.String("pidfile")
	if pidPath != "" {
		if err := process.WritePIDFile(pidPath); err != nil {
			logger.Fatalf("Failed to write PID file: %v", err)
		}
		defer process.RemovePIDFile(pidPath)
	}

	kernel.Anchor()

	var programCancel context.CancelFunc

	// Risefront names its parent and child sockets after this value. The
	// controller and a co-located agent share the same working directory in
	// the official image, so a distinct name keeps the agent from attaching
	// to the controller's listener and silently ignoring its own port.
	risefrontName := "nginx-ui"
	if agentmode.Enabled() {
		risefrontName = "nginx-ui-agent"
	}

	err = risefront.New(mainCtx, risefront.Config{
		Run: func(l []net.Listener) error {
			// The socket inherits the process umask when risefront binds it;
			// apply the configured mode so the reverse proxy user can connect.
			if network == "unix" {
				if err := process.ApplyUnixSocketMode(address, socketMode); err != nil {
					logger.Errorf("Apply listener socket mode: %v", err)
				}
			}
			// Create a new context for the program itself, derived from the main context.
			programCtx, cancel := context.WithCancel(mainCtx)
			// Store the cancel function so the Shutdown callback can use it.
			programCancel = cancel
			err := Program(programCtx, confPath)(l)

			// After a graceful handover this process does not exit: risefront
			// keeps it alive as a connection proxy in front of the newly spawned
			// binary. Its heap is dead but not yet returned to the OS, and inside
			// a memory-limited container the retired resident set is charged
			// against the same limit as the new process. Hand it back eagerly
			// instead of waiting for the background scavenger.
			debug.FreeOSMemory()

			// A signal-initiated stop is a real termination, so hand back the
			// connections the HTTP server no longer owns. Otherwise an open
			// WebSocket keeps the risefront parent waiting for it and the unit
			// can only stop the process with SIGKILL.
			if closeHijackedOnTermination(mainCtx, hijackedConns) {
				armShutdownExitGuard()
			}

			return err
		},
		Shutdown: func() {
			// This is called by risefront.Restart() to shut down the old program.
			if programCancel != nil {
				programCancel()
			}
		},
		Name:      risefrontName,
		Network:   network,
		Addresses: []string{address},
		LogHandler: func(loglevel risefront.LogLevel, kind string, args ...any) {
			logger := logger.GetLogger()
			args = append([]any{kind}, args...)
			switch loglevel {
			case risefront.DebugLevel:
				logger.Debug(args...)
			case risefront.InfoLevel:
				logger.Info(args...)
			case risefront.WarnLevel:
				logger.Warn(args...)
			case risefront.ErrorLevel:
				logger.Error(args...)
			case risefront.FatalLevel:
				logger.Fatal(args...)
			case risefront.PanicLevel:
				logger.Panic(args...)
			default:
				logger.Error(args...)
			}
		},
	})
	if err != nil && kernel.IsUnknownServerListenError(err) {
		logger.Error(err)
		os.Exit(1)
	}
}
