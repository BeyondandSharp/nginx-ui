package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/gin-gonic/gin"
)

func InitRouter(r *gin.RouterGroup) {
	g := r.Group("modules")
	g.GET("", List)
	g.GET("features", Features)
	g.GET("navigation", Navigation)
	g.GET(":name/settings", GetSettings)
	g.GET("registry", Registry)
	g.GET("audits", Audits)
	g.POST(":name/enable", Enable)
	g.POST(":name/disable", Disable)
	g.POST(":name/action", Action)
	g.Any(":name/http/*path", HTTPProxy)
	o := g.Group("", middleware.RequireSecureSession())
	o.PUT(":name/settings", UpdateSettings)
	g.POST(":name/restart", RestartWorker)
	g.POST(":name/rollback", Rollback)
	r.Any("module-api/*path", DispatchModuleAPI)
}

func List(c *gin.Context) {
	_, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"modules": agentmodules.List(c.Request.Context(), client)})
}

func Enable(c *gin.Context) {
	node, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	info, err := agentmodules.SetEnabled(c.Request.Context(), node, client, c.Param("name"), true)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ResetClaimCache(node.ID)
	c.JSON(http.StatusOK, info)
}

func Disable(c *gin.Context) {
	node, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	info, err := agentmodules.SetEnabled(c.Request.Context(), node, client, c.Param("name"), false)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	ResetClaimCache(node.ID)
	c.JSON(http.StatusOK, info)
}

type moduleActionRequest struct {
	Action string         `json:"action" binding:"required"`
	Params map[string]any `json:"params,omitempty"`
}

// Action runs a bounded module action. Modules remain responsible for their
// own validation; the controller only forwards to an enabled module.
func Action(c *gin.Context) {
	_, client, ok := runtimeClient(c)
	if !ok {
		return
	}
	name := c.Param("name")
	var request moduleActionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	state, err := client.ModuleStatusNamed(c.Request.Context(), name)
	if err != nil || !state.Enabled || !state.Active {
		c.JSON(http.StatusConflict, gin.H{"message": "module is not enabled"})
		return
	}
	result, err := client.RunModuleAction(c.Request.Context(), agentapi.ModuleActionRequest{
		Module: name, Action: request.Action, Params: request.Params,
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", result)
}
