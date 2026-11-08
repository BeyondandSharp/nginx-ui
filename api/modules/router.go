package modules

import (
	"net/http"

	plugins "github.com/0xJacky/Nginx-UI/api/plugins"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/gin-gonic/gin"
)

func InitRouter(r *gin.RouterGroup) {
	g := r.Group("modules")
	g.GET("", List)
	g.GET("features", Features)
	g.GET("navigation", Navigation)
	g.GET(":name/settings", GetSettings)
	g.GET("registry", Registry)
	g.GET("capabilities", Capabilities)
	g.GET("storage", Storage)
	// The plugin host is the local module host. Expose its artifact
	// installation and signature policy through the module surface so the
	// module manager is the single place that manages modules.
	g.GET("config", plugins.Config)
	g.POST(":name/enable", Enable)
	g.POST(":name/disable", Disable)
	g.POST(":name/action", Action)
	g.Any(":name/http/*path", HTTPProxy)
	o := g.Group("", middleware.RequireSecureSession())
	o.PUT(":name/settings", UpdateSettings)
	o.DELETE(":name", Uninstall)
	o.POST("install", plugins.Install)
	g.POST(":name/restart", RestartWorker)
	g.POST(":name/rollback", Rollback)
	r.Any("module-api/*path", DispatchModuleAPI)
}

func List(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	modules, err := nodemodule.List(c.Request.Context(), node, client)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"modules": modules})
}

func Enable(c *gin.Context) {
	setEnabled(c, true)
}

func Disable(c *gin.Context) {
	setEnabled(c, false)
}

func setEnabled(c *gin.Context, enabled bool) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if err := nodemodule.SetEnabled(c.Request.Context(), node, client, c.Param("name"), enabled); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if node != nil {
		ResetClaimCache(node.ID)
	}
	state, _ := nodemodule.Status(c.Request.Context(), node, client, c.Param("name"))
	c.JSON(http.StatusOK, state)
}

type moduleActionRequest struct {
	Action string         `json:"action" binding:"required"`
	Params map[string]any `json:"params,omitempty"`
}

// Action runs a bounded module action. Modules remain responsible for their
// own validation; the controller only forwards to an enabled module.
func Action(c *gin.Context) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	name := c.Param("name")
	var request moduleActionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	state, ok := nodemodule.Status(c.Request.Context(), node, client, name)
	if !ok || !state.Enabled || !state.Active {
		c.JSON(http.StatusConflict, gin.H{"message": "module is not enabled"})
		return
	}
	allowed, err := nodemodule.Permission(c.Request.Context(), node, client, name, "action")
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	if !allowed {
		c.JSON(http.StatusForbidden, gin.H{"message": "module lacks the action permission"})
		return
	}
	result, err := nodemodule.Run(c.Request.Context(), node, client, name, request.Action, request.Params)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", result)
}
