package modules

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/modulehttp"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/gin-gonic/gin"
)

// claimCacheTTL bounds how long the controller trusts a runtime node's legacy
// claims. Reading them costs one request per module, so caching keeps ordinary
// API traffic from paying that cost on every call.
const claimCacheTTL = 10 * time.Second

type claimEntry struct {
	prefixes []string
	at       time.Time
}

var runtimeClaimCache sync.Map // node id -> claimEntry

// normalisePrefix returns the comparable form of a claimed prefix.
func normalisePrefix(prefix string) string {
	return strings.TrimRight(strings.TrimSpace(prefix), "/")
}

// legacyClaim reports whether path falls under one of the claimed prefixes.
func legacyClaim(routes []agentapi.ModuleLegacyRoute, path string) bool {
	for _, route := range routes {
		prefix := normalisePrefix(route.Prefix)
		if prefix == "" {
			continue
		}
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// routeClaim reports whether an exact module route matches the request.
func routeClaim(routes []agentapi.ModuleRoute, method, path string) bool {
	for _, route := range routes {
		if strings.EqualFold(route.Method, method) && strings.Trim(route.Path, "/") == path {
			return true
		}
	}
	return false
}

func localLegacyPrefixes() []string {
	prefixes := make([]string, 0)
	for _, plugin := range plugins.LocalModuleRegistry() {
		if !plugin.Enabled {
			continue
		}
		for _, route := range plugin.LegacyRoutes {
			if prefix := normalisePrefix(route.Prefix); prefix != "" {
				prefixes = append(prefixes, prefix)
			}
		}
	}
	return prefixes
}

func runtimeLegacyPrefixes(c *gin.Context) []string {
	if !nodecontext.IsRuntime(c) {
		return nil
	}
	node, ok := nodecontext.Node(c)
	if !ok {
		return nil
	}
	if value, ok := runtimeClaimCache.Load(node.ID); ok {
		entry := value.(claimEntry)
		if time.Since(entry.at) < claimCacheTTL {
			return entry.prefixes
		}
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		return nil
	}
	prefixes := make([]string, 0)
	for _, module := range agentmodules.List(c.Request.Context(), client) {
		if !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		for _, route := range module.LegacyRoutes {
			if prefix := normalisePrefix(route.Prefix); prefix != "" {
				prefixes = append(prefixes, prefix)
			}
		}
	}
	runtimeClaimCache.Store(node.ID, claimEntry{prefixes: prefixes, at: time.Now()})
	return prefixes
}

// ResetClaimCache drops cached runtime claims, for example after a module is
// installed or disabled.
func ResetClaimCache(nodeID uint64) {
	runtimeClaimCache.Delete(nodeID)
}

func claimPath(prefixes []string, path string) bool {
	for _, prefix := range prefixes {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// hasLegacyClaim reports whether any enabled module claims the path. It only
// reads registry metadata so the request body stays untouched for the
// built-in handler.
func hasLegacyClaim(c *gin.Context, path string) bool {
	if claimPath(localLegacyPrefixes(), path) {
		return true
	}
	return claimPath(runtimeLegacyPrefixes(c), path)
}

// LegacyDispatch lets an enabled module take over requests for an existing API
// prefix before the built-in handler runs. A request no module claims falls
// through unchanged.
func LegacyDispatch() gin.HandlerFunc {
	return func(c *gin.Context) {
		// WebSocket upgrades keep their dedicated route until the module
		// gateway can tunnel duplex streams.
		if c.Request.Header.Get("Upgrade") != "" {
			c.Next()
			return
		}
		path := c.Request.URL.Path
		if !hasLegacyClaim(c, path) {
			c.Next()
			return
		}
		if !dispatchToModule(c, path, true) {
			c.Next()
			return
		}
		c.Abort()
	}
}

// DispatchLegacy serves a request whose built-in handler has been removed. It
// is registered explicitly for a migrated prefix.
func DispatchLegacy(c *gin.Context) {
	if !dispatchToModule(c, c.Request.URL.Path, true) {
		c.JSON(http.StatusNotFound, gin.H{"message": "module route not found"})
		return
	}
	c.Abort()
}

func hasPermission(permissions []string, permission string) bool {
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

// dispatchToModule finds the claiming module and invokes it with HTTP
// semantics. It returns false when no module claims the request.
func dispatchToModule(c *gin.Context, path string, legacy bool) bool {
	for _, plugin := range plugins.LocalModuleRegistry() {
		if !plugin.Enabled {
			continue
		}
		matched := routeClaim(plugin.Routes, c.Request.Method, path)
		if legacy && legacyClaim(plugin.LegacyRoutes, path) {
			matched = true
		}
		if !matched {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
		raw, err := plugins.RunLocalHTTP(c.Request.Context(), plugin.Name, c.Request.Method, path, c.Request.URL.RawQuery, body)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return true
		}
		modulehttp.Write(c, raw)
		return true
	}

	if !nodecontext.IsRuntime(c) {
		return false
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return true
	}
	for _, module := range agentmodules.List(c.Request.Context(), client) {
		if !module.Enabled || !module.Active || module.Error != "" {
			continue
		}
		matched := routeClaim(module.Routes, c.Request.Method, path)
		if legacy && legacyClaim(module.LegacyRoutes, path) {
			matched = true
		}
		if !matched {
			continue
		}
		if !hasPermission(module.Permissions, "http") {
			c.JSON(http.StatusForbidden, gin.H{"message": "module lacks the http permission"})
			return true
		}
		body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
		raw, err := client.RunModuleAction(c.Request.Context(), agentapi.ModuleActionRequest{
			Module: module.Name, Action: "http",
			Params: map[string]any{
				"method": c.Request.Method, "path": path,
				"query": c.Request.URL.RawQuery, "body": string(body),
				"legacy": legacy,
			},
		})
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return true
		}
		modulehttp.Write(c, raw)
		return true
	}
	return false
}
