package plugins

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/audit"
	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	"github.com/0xJacky/Nginx-UI/internal/coremodules"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/moduleio"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/0xJacky/Nginx-UI/internal/storagehost"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

var (
	hostOnce sync.Once
	host     *coremodules.Host
	hostErr  error
	// hostStorage owns the storage gateway and the module providers. The
	// WebSocket gateway starts a module outside the host action path, so it
	// reads the manager here to export the same grants.
	hostStorage *storagehost.Manager
)

// Plugin is the controller-facing view of a local module.
type Plugin struct {
	Manifest agentapi.ModuleManifest `json:"manifest"`
	Enabled  bool                    `json:"enabled"`
	Health   string                  `json:"health,omitempty"`
}

func pluginFromState(state agentapi.ModuleState) Plugin {
	return Plugin{
		Manifest: agentapi.ModuleManifest{
			Name: state.Name, Version: state.Version, APIVersion: state.APIVersion,
			Kind: state.Kind, Runtime: state.Runtime, Routes: state.Routes,
			LegacyRoutes: state.LegacyRoutes, Menu: state.Menu, Permissions: state.Permissions,
			Features: state.Features, Dependencies: state.Dependencies,
			Provides: state.Provides, Capabilities: state.Capabilities,
			CapabilityScopes: state.CapabilityScopes, Pages: state.Pages,
			SHA256: state.SHA256,
			Entry:  state.Entry, Env: state.Env,
		},
		Enabled: state.Enabled,
		Health:  state.Health,
	}
}

// resetHostForTest clears the process-wide local host. Tests only.
func resetHostForTest() {
	hostOnce = sync.Once{}
	host = nil
	hostErr = nil
	hostStorage = nil
}

func getHost() (*coremodules.Host, error) {
	hostOnce.Do(func() {
		root := coremodules.DefaultRoot()
		dataRoot := os.Getenv("NGINX_UI_MODULE_DATA_ROOT")
		if dataRoot == "" {
			dataRoot = "/etc/nginx-ui/module-data"
		}
		storageManager := storagehost.New(dataRoot)
		hostStorage = storageManager
		host, hostErr = coremodules.New(coremodules.Config{
			Root: root, DataRoot: dataRoot, Builtins: builtinmodules.All(),
			ExtraEnv: storageManager.EnvFor,
		})
		if hostErr == nil {
			// The files module replaced these two artifacts; removing their
			// left-over state keeps the registry free of dead entries.
			for _, legacy := range []string{"nginx-files", "nginx-apply", "nginx-performance", "nginx-log", "nginx-acme", "nginx-dns", "nginx-terminal", "nginx-selfcheck"} {
				_ = host.Disable(legacy)
			}
			_ = installLicenseModule(host)
			_ = installGeoIPModule(host)
			_ = installNotifyModule(host)
			_ = installAuditModule(host)
			_ = installMetricsDisplayModule(host)
			_ = installAIModule(host)
			_ = installSelfcheckModule(host)
			_ = installTerminalModule(host)
			_ = installUpgradeModule(host)
			_ = installCertStoreModule(host)
			_ = installDNSModule(host)
			_ = installAcmeModule(host)
			_ = installNginxManagementModule(host)
			_ = installLogStoreModule(host)
			_ = installBackupModule(host)
			_ = installHostModeModule(host)
			_ = installUsersExtModule(host)
			_ = installNodesModule(host)
		}
	})
	return host, hostErr
}

// moduleStorageEnv returns the storage gateway environment of one module. An
// HTTP action receives these variables through the host's ExtraEnv; a WebSocket
// process is started by the gateway directly, so it builds them here from the
// same module state.
func moduleStorageEnv(name string) []string {
	h, err := getHost()
	if err != nil || h == nil || hostStorage == nil {
		return nil
	}
	state, ok := h.Status(name)
	if !ok || !state.Installed || !state.Enabled {
		return nil
	}
	extra, err := hostStorage.EnvFor(pluginFromState(state).Manifest)
	if err != nil || len(extra) == 0 {
		return nil
	}
	keys := make([]string, 0, len(extra))
	for key := range extra {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+extra[key])
	}
	return env
}

func InitRouter(r *gin.RouterGroup) {
	EnableLocalWriteHook()
	EnableLocalReadHooks()
	EnableLocalPathHooks()
	EnableLocalOpenHook()
	// The dashboard prefers the collector module and falls back to the
	// in-process implementation when the artifact is unavailable.
	performance.SetSnapshotProvider(RunLocalCollector)
	nodemodule.SetLocal(localRunner{})
	// Core packages that move into a module reach the files module through
	// this seam instead of importing the plugin host.
	moduleio.SetRunners(RunLocalFiles, RunLocalApply)
	moduleio.SetTerminalRunners(EnsureLocalTerminal, RunLocalTerminal)
	g := r.Group("plugins")
	g.GET("", List)
	g.GET("config", Config)
	g.GET(":name", Get)
	g.POST(":name/restart", RestartWorker)
	g.POST(":name/rollback", Rollback)
	o := g.Group("", middleware.RequireSecureSession())
	{
		o.POST("install", Install)
		o.POST(":name/install", InstallBundled)
		o.POST(":name/enable", Enable)
		o.POST(":name/disable", Disable)
		o.DELETE(":name", Remove)
	}
	g.Any(":name/proxy/*path", Proxy)
	g.GET(":name/ws", WebSocket)
}

// MountPoints mirrors coremodules.MountPoints for callers in the router
// package that should not import the module host directly.
type MountPoints = coremodules.MountPoints

// MountBuiltinModules mounts the routes of the modules compiled into the core.
// Availability is checked lazily so startup never depends on the module host
// state file.
func MountBuiltinModules(points MountPoints) {
	for _, item := range builtinmodules.All() {
		router, ok := item.(coremodules.BuiltinRouter)
		if !ok {
			continue
		}
		name := item.Manifest().Name
		gate := func(r *gin.RouterGroup) *gin.RouterGroup {
			if r == nil {
				return nil
			}
			return r.Group("", func(c *gin.Context) {
				host, err := getHost()
				if err == nil && host != nil && !host.BuiltinAvailable(name) {
					c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"message": "module is not available"})
					return
				}
				c.Next()
			})
		}
		router.Mount(MountPoints{
			Public:         gate(points.Public),
			Local:          gate(points.Local),
			Proxy:          gate(points.Proxy),
			WebSocket:      gate(points.WebSocket),
			Setup:          gate(points.Setup),
			LocalWebSocket: gate(points.LocalWebSocket),
			Root:           gate(points.Root),
		})
	}
}

func Config(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"signature_required": strings.TrimSpace(os.Getenv("NGINX_UI_PLUGIN_PUBLIC_KEY")) != "",
	})
}

func List(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	states := h.List()
	plugins := make([]Plugin, 0, len(states))
	for _, state := range states {
		plugins = append(plugins, pluginFromState(state))
	}
	c.JSON(http.StatusOK, gin.H{"plugins": plugins})
}

func Get(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	state, ok := h.Status(c.Param("name"))
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"message": "plugin not found"})
		return
	}
	c.JSON(http.StatusOK, pluginFromState(state))
}

type installRequest struct {
	Manifest  json.RawMessage `json:"manifest" binding:"required"`
	Artifact  string          `json:"artifact" binding:"required"`
	Signature string          `json:"signature,omitempty"`
}

func verifyPluginSignature(raw []byte, signature string) error {
	encoded := strings.TrimSpace(os.Getenv("NGINX_UI_PLUGIN_PUBLIC_KEY"))
	if encoded == "" {
		return nil
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		key, err = hex.DecodeString(encoded)
	}
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("NGINX_UI_PLUGIN_PUBLIC_KEY is not a valid Ed25519 public key")
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("plugin signature is missing or invalid")
	}
	if !ed25519.Verify(ed25519.PublicKey(key), raw, sig) {
		return errors.New("plugin signature verification failed")
	}
	return nil
}

func Install(c *gin.Context) {
	var request installRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err := verifyPluginSignature(request.Manifest, request.Signature); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	var manifest agentapi.ModuleManifest
	if err := json.Unmarshal(request.Manifest, &manifest); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	artifact, err := base64.StdEncoding.DecodeString(request.Artifact)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if db := model.UseDB(); db != nil {
		if err := db.Exec("CREATE TABLE IF NOT EXISTS plugin_migrations (plugin_name TEXT NOT NULL, version TEXT NOT NULL, checksum TEXT NOT NULL, applied_at DATETIME NOT NULL, PRIMARY KEY (plugin_name, version, checksum))").Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"message": "create plugin migration table: " + err.Error()})
			return
		}
		for _, migration := range manifest.Migrations {
			if strings.TrimSpace(migration) == "" {
				continue
			}
			sum := sha256.Sum256([]byte(migration))
			checksum := hex.EncodeToString(sum[:])
			var count int64
			db.Table("plugin_migrations").Where("plugin_name = ? AND version = ? AND checksum = ?", manifest.Name, manifest.Version, checksum).Count(&count)
			if count > 0 {
				continue
			}
			if err := db.Exec(migration).Error; err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": "plugin migration failed: " + err.Error()})
				return
			}
			if err := db.Exec("INSERT INTO plugin_migrations (plugin_name, version, checksum, applied_at) VALUES (?, ?, ?, ?)", manifest.Name, manifest.Version, checksum, time.Now()).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": "record plugin migration: " + err.Error()})
				return
			}
		}
	}
	if len(manifest.Migrations) > 0 && !hasDeclaredPermission(manifest.Permissions, "database") {
		c.JSON(http.StatusBadRequest, gin.H{"message": "plugin migrations require the database permission"})
		return
	}
	if len(manifest.Menu) > 0 && !hasDeclaredPermission(manifest.Permissions, "ui") {
		c.JSON(http.StatusBadRequest, gin.H{"message": "plugin menu requires the ui permission"})
		return
	}
	state, err := h.InstallArtifact(c.Request.Context(), manifest, artifact)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, pluginFromState(state))
}

// InstallBundled installs one module that ships with the core.
func InstallBundled(c *gin.Context) {
	name := c.Param("name")
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if state, ok := h.Status(name); ok && state.Builtin {
		if state.Mandatory {
			c.JSON(http.StatusBadRequest, gin.H{"message": "module is mandatory"})
			return
		}
		if err := h.SetEnabled(name, true); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}
		state, _ = h.Status(name)
		c.JSON(http.StatusOK, pluginFromState(state))
		return
	}
	if _, ok := localModuleSpecByName(name); !ok {
		if IsControllerArtifact(name) {
			if err := ensureControllerArtifact(name); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
				return
			}
			state, _ := h.Status(name)
			c.JSON(http.StatusOK, pluginFromState(state))
			return
		}
		c.JSON(http.StatusNotFound, gin.H{"message": "unknown bundled module"})
		return
	}
	if err := ensureLocalModule(c.Request.Context(), name); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	state, _ := h.Status(name)
	c.JSON(http.StatusOK, pluginFromState(state))
}

func Remove(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	cascade := c.Query("cascade") == "true"
	removed, err := h.Uninstall(c.Param("name"), cascade)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if c.Query("purge") == "true" {
		for _, name := range removed {
			if purgeErr := h.PurgeData(name); purgeErr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"message": purgeErr.Error()})
				return
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"removed": removed})
}

// PurgeModuleData removes the private data directory of a local module after it
// has been uninstalled. The module management API uses it to offer the same
// remove-and-purge behavior the plugin host route has.
func PurgeModuleData(name string) error {
	h, err := getHost()
	if err != nil {
		return err
	}
	return h.PurgeData(name)
}

func Enable(c *gin.Context) {
	setEnabled(c, true)
}

func Disable(c *gin.Context) {
	setEnabled(c, false)
}

func setEnabled(c *gin.Context, enabled bool) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if err := h.SetEnabled(c.Param("name"), enabled); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func hasDeclaredPermission(permissions []string, permission string) bool {
	if len(permissions) == 0 {
		return true
	}
	for _, item := range permissions {
		if item == permission || item == "*" {
			return true
		}
	}
	return false
}

func Proxy(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if !h.Permission(c.Param("name"), "http") {
		c.JSON(http.StatusForbidden, gin.H{"message": "plugin lacks the http permission"})
		return
	}
	body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
	result, err := h.InvokeHTTP(c.Request.Context(), c.Param("name"), c.Request.Method,
		strings.TrimPrefix(c.Param("path"), "/"), c.Request.URL.RawQuery, body)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	modulehttp.Write(c, result)
	// The module handler runs in another process, so the audit redaction
	// markers it set travel with the envelope.
	if sensitiveRequest, sensitiveResponse := modulehttp.Sensitivity(result); sensitiveRequest || sensitiveResponse {
		if sensitiveRequest {
			audit.MarkSensitiveRequest(c)
		}
		if sensitiveResponse {
			audit.MarkSensitiveResponse(c)
		}
	}
}

// CloseHost stops every resident module process (daemons and worker pools)
// and drops the process-wide host. It is called on program shutdown so a
// daemon cannot outlive the core and collide with the next instance's socket.
func CloseHost() {
	if host != nil {
		_ = host.Close()
	}
}
