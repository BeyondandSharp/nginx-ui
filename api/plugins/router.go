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
	"strings"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/localmodules"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

var (
	hostOnce sync.Once
	host     *localmodules.Host
	hostErr  error
)

func getHost() (*localmodules.Host, error) {
	hostOnce.Do(func() {
		root := os.Getenv("NGINX_UI_PLUGINS_DIR")
		host, hostErr = localmodules.New(root)
	})
	return host, hostErr
}

func InitRouter(r *gin.RouterGroup) {
	EnableLocalWriteHook()
	EnableLocalReadHooks()
	EnableLocalPathHooks()
	EnableLocalOpenHook()
	g := r.Group("plugins")
	g.GET("", List)
	g.GET("config", Config)
	g.GET(":name", Get)
	o := g.Group("", middleware.RequireSecureSession())
	{
		o.POST("install", Install)
		o.POST(":name/enable", Enable)
		o.POST(":name/disable", Disable)
		o.DELETE(":name", Remove)
	}
	g.Any(":name/proxy/*path", Proxy)
	g.GET(":name/ws", WebSocket)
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
	c.JSON(http.StatusOK, gin.H{"plugins": h.List()})
}

func Get(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	for _, plugin := range h.List() {
		if plugin.Manifest.Name == c.Param("name") {
			c.JSON(http.StatusOK, plugin)
			return
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"message": "plugin not found"})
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
	plugin, err := h.Install(manifest, artifact)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, plugin)
}

func Remove(c *gin.Context) {
	h, err := getHost()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": err.Error()})
		return
	}
	if err := h.Remove(c.Param("name")); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	c.Status(http.StatusNoContent)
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
	result, err := h.Invoke(c.Request.Context(), c.Param("name"), c.Request.Method,
		strings.TrimPrefix(c.Param("path"), "/"), c.Request.URL.RawQuery, body)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if json.Valid(result) {
		c.Data(http.StatusOK, "application/json; charset=utf-8", result)
		return
	}
	c.Data(http.StatusOK, "application/octet-stream", result)
}
