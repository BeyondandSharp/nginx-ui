package nginx_log

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/modules/logstore/nginxlog"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
)

// serviceContextProvider resolves the context that owns the nginx log services.
// The core installs a provider returning kernel.Context, and the log-store
// daemon installs its cancelable process context. The package deliberately does
// not import the kernel itself: this file is linked into the daemon artifact,
// and linking the whole kernel would pull the core services into it.
var (
	serviceContextMu       sync.RWMutex
	serviceContextProvider func(*gin.Context) context.Context
)

// SetServiceContext installs a fixed process-scoped context. It is meant for
// the log-store daemon, which keeps one service for the lifetime of its
// process.
func SetServiceContext(ctx context.Context) {
	SetServiceContextProvider(func(*gin.Context) context.Context { return ctx })
}

// SetServiceContextProvider installs the resolver the core uses to reach
// kernel.Context. A handler that starts the service must never receive a
// request-scoped context: the service would stop when the request ended.
func SetServiceContextProvider(provider func(*gin.Context) context.Context) {
	serviceContextMu.Lock()
	defer serviceContextMu.Unlock()
	serviceContextProvider = provider
}

// ServiceContext returns the context that owns the nginx log services.
func ServiceContext(c *gin.Context) context.Context {
	serviceContextMu.RLock()
	provider := serviceContextProvider
	serviceContextMu.RUnlock()
	if provider != nil {
		if ctx := provider(c); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

// EnableAdvancedIndexing enables advanced indexing for nginx logs
func EnableAdvancedIndexing(c *gin.Context) {
	err := settings.Update(func() {
		settings.NginxLogSettings.IndexingEnabled = true
	})
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	// Start the nginx_log services. The log-store daemon passes its own
	// process-scoped context through SetServiceContext; the core keeps
	// kernel.Context so the service survives the request.
	nginx_log.InitializeServices(ServiceContext(c))

	// Hand the log paths already discovered from the nginx configuration to the
	// freshly started services. InitializeServices seeds them too, but it exits
	// early when the services happen to be running already, so sync again here.
	nginx_log.SyncDiscoveredLogPaths()

	c.JSON(http.StatusOK, gin.H{
		"message": "Advanced indexing enabled successfully",
	})
}

// DisableAdvancedIndexing disables advanced indexing for nginx logs
func DisableAdvancedIndexing(c *gin.Context) {
	err := settings.Update(func() {
		settings.NginxLogSettings.IndexingEnabled = false
	})
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	// Stop the nginx_log services
	nginx_log.StopServices()

	c.JSON(http.StatusOK, gin.H{
		"message": "Advanced indexing disabled successfully",
	})
}

// GetAdvancedIndexingStatus returns the current status of advanced indexing
func GetAdvancedIndexingStatus(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		c.JSON(http.StatusOK, gin.H{"enabled": false})
		return
	}
	enabled := settings.NginxLogSettings.IndexingEnabled

	c.JSON(http.StatusOK, gin.H{
		"enabled": enabled,
	})
}

// GetDefaultLogDir returns the directory nginx writes its default access log
// to. The site editor uses it to propose a per-site access_log path: a log
// placed next to the default one is inside the log directory whitelist, so it
// can be read and indexed without any further configuration.
func GetDefaultLogDir(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		c.JSON(http.StatusOK, gin.H{"access_log_dir": "/var/log/nginx"})
		return
	}
	dir := ""
	if accessLogPath := nginx.GetAccessLogPath(); accessLogPath != "" {
		dir = filepath.Dir(accessLogPath)
	} else if prefix := nginx.GetPrefix(); prefix != "" {
		// nginx may not be running or may declare no access_log at all; the
		// logs directory under the nginx prefix is whitelisted too.
		dir = filepath.Join(prefix, "logs")
	}

	c.JSON(http.StatusOK, gin.H{
		"access_log_dir": dir,
	})
}
