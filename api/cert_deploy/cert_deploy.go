// Package cert_deploy serves the deploy targets certificates are pushed to
// and the outcomes of the pushes.
package cert_deploy

import (
	"context"
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/cert/deploy"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/spf13/cast"
	"github.com/uozi-tech/cosy"
)

const (
	// validateTimeout bounds the configuration check on save.
	validateTimeout = 30 * time.Second
	// deploymentsLimit bounds the history one request returns.
	deploymentsLimit = 50
)

// InitRouter mounts the deploy target endpoints. The handlers are named and
// exported so the certificate page of a standalone agent node can call them
// directly from the controller-side dispatch table; the routes and guards are
// the ones this router always mounted.
func InitRouter(r *gin.RouterGroup) {
	mutation := mutationMiddleware()

	g := r.Group("/cert_deploy_targets")
	{
		g.GET("/:id", GetDeployTarget)
		g.GET("", GetDeployTargetList)
		g.POST("", chain(mutation, CreateDeployTarget)...)
		g.POST("/:id", chain(mutation, ModifyDeployTarget)...)
		g.DELETE("/:id", chain(mutation, DestroyDeployTarget)...)
		g.PATCH("/:id", chain(mutation, RecoverDeployTarget)...)
	}

	// Target kinds enabled plugins offer, with the schema of their form.
	r.GET("/cert_deploy_targets/kinds", ListKinds)
	r.GET("/cert_deploy_targets/:id/deployments", ListDeployments)
	r.GET("/certs/:id/deploy_targets", ListCertificateTargets)

	// Pushing sends private keys to an external target.
	o := r.Group("", mutation...)
	{
		o.POST("/cert_deploy_targets/test", TestTarget)
		o.POST("/cert_deploy_targets/:id/deploy", DeployTarget)
		o.POST("/certs/:id/deploy", DeployCertificate)
	}
}

// mutationMiddleware guards the endpoints that decide where private keys are
// sent: they need an interactive administrator with a secure session and stay
// closed in demo mode. A controller that already checked its own user signs the
// forwarded request as a node, so accept that node principal too.
func mutationMiddleware() []gin.HandlerFunc {
	return []gin.HandlerFunc{
		middleware.RequireInteractiveUserOrProxy(),
		middleware.RequireSecureSession(),
		middleware.RejectInDemo(),
	}
}

// chain appends one handler to a guard list without mutating the list.
func chain(guards []gin.HandlerFunc, handler gin.HandlerFunc) []gin.HandlerFunc {
	handlers := make([]gin.HandlerFunc, 0, len(guards)+1)
	handlers = append(handlers, guards...)
	handlers = append(handlers, handler)
	return handlers
}

// GetDeployTarget returns one deploy target.
func GetDeployTarget(c *gin.Context) {
	core := cosy.Core[model.CertDeployTarget](c)
	core.PrepareHook(redactForServiceTokens)
	core.Get()
}

// GetDeployTargetList returns the deploy targets with their configuration
// hidden from MCP service tokens.
func GetDeployTargetList(c *gin.Context) {
	core := cosy.Core[model.CertDeployTarget](c)
	core.PrepareHook(listDeployTargetsHook)
	core.PagingList()
}

// CreateDeployTarget creates a deploy target.
func CreateDeployTarget(c *gin.Context) {
	core := cosy.Core[model.CertDeployTarget](c)
	core.PrepareHook(validateTarget)
	core.Create()
}

// ModifyDeployTarget updates a deploy target.
func ModifyDeployTarget(c *gin.Context) {
	core := cosy.Core[model.CertDeployTarget](c)
	core.PrepareHook(validateTarget)
	core.Modify()
}

// DestroyDeployTarget deletes a deploy target.
func DestroyDeployTarget(c *gin.Context) {
	cosy.Core[model.CertDeployTarget](c).Destroy()
}

// RecoverDeployTarget restores a soft-deleted deploy target.
func RecoverDeployTarget(c *gin.Context) {
	cosy.Core[model.CertDeployTarget](c).Recover()
}

// redactedTarget is a target without its configuration values.
type redactedTarget struct {
	model.Model
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	CertID  uint64 `json:"cert_id"`
	Enabled bool   `json:"enabled"`
}

func redactTarget(target *model.CertDeployTarget) redactedTarget {
	return redactedTarget{
		Model:   target.Model,
		Name:    target.Name,
		Kind:    target.Kind,
		CertID:  target.CertID,
		Enabled: target.Enabled,
	}
}

// redactForServiceTokens keeps the credentials of a target away from MCP
// service tokens, which only read.
func redactForServiceTokens(ctx *cosy.Ctx[model.CertDeployTarget]) {
	if internalmcp.IsServiceTokenRequest(ctx.Context) {
		ctx.SetTransformer(redactTarget)
	}
}

// listDeployTargetsHook configures the list filters of deploy targets.
func listDeployTargetsHook(ctx *cosy.Ctx[model.CertDeployTarget]) {
	ctx.SetFussy("name").SetEqual("kind", "cert_id", "enabled")
	redactForServiceTokens(ctx)
}

// validateTarget checks the certificate binding and lets the plugin behind
// the kind check the configuration when a target is created or its kind or
// values change. The payload may carry only some fields on modify, so the
// stored ones fill the gaps.
func validateTarget(ctx *cosy.Ctx[model.CertDeployTarget]) {
	ctx.BeforeExecuteHook(func(ctx *cosy.Ctx[model.CertDeployTarget]) {
		if _, hasCert := ctx.Payload["cert_id"]; hasCert && ctx.Model.CertID != 0 {
			if _, err := query.Cert.Where(query.Cert.ID.Eq(ctx.Model.CertID)).First(); err != nil {
				ctx.AbortWithError(err)
				return
			}
		}

		_, hasKind := ctx.Payload["kind"]
		_, hasConfig := ctx.Payload["config"]
		if !hasKind && !hasConfig {
			return
		}
		kind := ctx.Model.Kind
		if !hasKind {
			kind = ctx.OriginModel.Kind
		}
		config := ctx.Model.Config
		if !hasConfig {
			config = ctx.OriginModel.Config
		}

		validateCtx, cancel := context.WithTimeout(ctx.RequestContext(), validateTimeout)
		defer cancel()
		if err := deploy.ValidateConfig(validateCtx, kind, config); err != nil {
			ctx.AbortWithError(err)
		}
	})
}

// ListKinds returns the target kinds enabled cert.deploy plugins offer.
func ListKinds(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"data": deploy.Kinds()})
}

// ListDeployments returns the latest outcomes of a target, newest first,
// optionally of one certificate.
func ListDeployments(c *gin.Context) {
	deployments, err := deploy.Deployments(cast.ToUint64(c.Param("id")), cast.ToUint64(c.Query("cert_id")), deploymentsLimit)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": deployments})
}

// certificateTarget is a target bound to a certificate with its latest
// outcome for that certificate.
type certificateTarget struct {
	Target redactedTarget `json:"target"`
	// KindName is the display name of the kind, empty when no enabled
	// plugin offers it right now.
	KindName string                `json:"kind_name,omitempty"`
	Last     *model.CertDeployment `json:"last,omitempty"`
}

// ListCertificateTargets returns every target bound to a certificate with
// its latest outcome.
func ListCertificateTargets(c *gin.Context) {
	certID := cast.ToUint64(c.Param("id"))
	targets, err := deploy.TargetsOf(certID)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	kindNames := map[string]string{}
	for _, kind := range deploy.Kinds() {
		kindNames[kind.Kind] = kind.Name
	}

	list := make([]certificateTarget, 0, len(targets))
	for _, target := range targets {
		list = append(list, certificateTarget{
			Target:   redactTarget(target),
			KindName: kindNames[target.Kind],
			Last:     deploy.LatestDeployment(target.ID, certID),
		})
	}
	c.JSON(http.StatusOK, gin.H{"data": list})
}

// testTargetRequest is a target configuration to try against a certificate.
type testTargetRequest struct {
	Kind   string            `json:"kind" binding:"required"`
	Config map[string]string `json:"config"`
	// CertID picks the certificate, 0 picks the first one nginx serves.
	CertID uint64 `json:"cert_id"`
}

// TestTarget runs a dry run of a target configuration: the plugin checks the
// target without changing anything. Nothing is recorded.
func TestTarget(c *gin.Context) {
	var req testTargetRequest
	if !cosy.BindAndValid(c, &req) {
		return
	}

	if err := deploy.ValidateConfig(c.Request.Context(), req.Kind, req.Config); err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	message, err := deploy.DryRun(c.Request.Context(), req.Kind, req.Config, req.CertID)
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": message})
}

// DeployTarget pushes every certificate bound to a target once.
func DeployTarget(c *gin.Context) {
	results, err := deploy.DeployTarget(c.Request.Context(), cast.ToUint64(c.Param("id")))
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": results})
}

// DeployCertificate pushes a certificate to every enabled target bound to
// it once.
func DeployCertificate(c *gin.Context) {
	results, err := deploy.DeployCertificate(c.Request.Context(), cast.ToUint64(c.Param("id")))
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": results})
}
