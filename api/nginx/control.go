package nginx

import (
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	internalconfig "github.com/0xJacky/Nginx-UI/internal/config"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/uozi-tech/cosy"
)

type restartRequest struct {
	OperationID string `json:"operation_id"`
}

type startRestartFunc func(operationID string) (*nginx.ControlOperation, error)

const reloadCooldown = 2 * time.Second

type reloadGate struct {
	mutex        sync.Mutex
	inFlight     bool
	lastFinished time.Time
	cooldown     time.Duration
}

type reloadDependencies struct {
	now              func() time.Time
	tryLockApply     func() (release func(), ok bool)
	tryTestAndReload func() (testResult, reloadResult *nginx.ControlResult, ok bool)
}

var manualReloadGate = &reloadGate{cooldown: reloadCooldown}

func defaultReloadDependencies() reloadDependencies {
	return reloadDependencies{
		now:              time.Now,
		tryLockApply:     internalconfig.TryLockApply,
		tryTestAndReload: nginx.TryTestAndReload,
	}
}

func (gate *reloadGate) tryStart(now time.Time) (ok bool, retryAfter time.Duration) {
	gate.mutex.Lock()
	defer gate.mutex.Unlock()

	if gate.inFlight {
		return false, 0
	}
	if !gate.lastFinished.IsZero() {
		retryAfter = gate.cooldown - now.Sub(gate.lastFinished)
		if retryAfter > 0 {
			return false, retryAfter
		}
	}

	gate.inFlight = true
	return true, 0
}

func (gate *reloadGate) finish(now time.Time, attempted bool) {
	gate.mutex.Lock()
	gate.inFlight = false
	if attempted {
		gate.lastFinished = now
	}
	gate.mutex.Unlock()
}

func buildNamespaceTestConfigResponse(namespaceID uint64, siteCount, streamCount int, result nginx.TestConfigResult) gin.H {
	return gin.H{
		"message":        result.Message,
		"level":          result.Level,
		"namespace_id":   namespaceID,
		"site_count":     siteCount,
		"stream_count":   streamCount,
		"test_scope":     result.TestScope,
		"sandbox_status": result.SandboxStatus,
		"sandbox_reason": result.SandboxReason,
		"error_category": result.ErrorCategory,
	}
}

type namespaceTestConfigDependencies struct {
	findNamespace   func(namespaceID uint64) (*model.Namespace, error)
	findSitePaths   func(namespaceID uint64) ([]string, error)
	findStreamPaths func(namespaceID uint64) ([]string, error)
	testConfig      func(namespace *nginx.NamespaceInfo, sitePaths, streamPaths []string) nginx.TestConfigResult
}

func defaultNamespaceTestConfigDependencies() namespaceTestConfigDependencies {
	return namespaceTestConfigDependencies{
		findNamespace: func(namespaceID uint64) (*model.Namespace, error) {
			ns := query.Namespace
			return ns.Where(ns.ID.Eq(namespaceID)).First()
		},
		findSitePaths: func(namespaceID uint64) ([]string, error) {
			s := query.Site
			sites, err := s.Where(s.NamespaceID.Eq(namespaceID)).Find()
			if err != nil {
				return nil, err
			}

			paths := make([]string, 0, len(sites))
			for _, site := range sites {
				paths = append(paths, site.Path)
			}
			return paths, nil
		},
		findStreamPaths: func(namespaceID uint64) ([]string, error) {
			st := query.Stream
			streams, err := st.Where(st.NamespaceID.Eq(namespaceID)).Find()
			if err != nil {
				return nil, err
			}

			paths := make([]string, 0, len(streams))
			for _, stream := range streams {
				paths = append(paths, stream.Path)
			}
			return paths, nil
		},
		testConfig: nginx.SandboxTestConfigWithPaths,
	}
}

// Reload reloads the nginx
func Reload(c *gin.Context) {
	reload(c, defaultReloadDependencies(), manualReloadGate)
}

func reload(c *gin.Context, dependencies reloadDependencies, gate *reloadGate) {
	node, client, remote, ok := controlTarget(c)
	if !ok {
		return
	}

	started, retryAfter := gate.tryStart(dependencies.now())
	if !started {
		if retryAfter > 0 {
			seconds := int(math.Ceil(retryAfter.Seconds()))
			c.Header("Retry-After", strconv.Itoa(seconds))
			c.JSON(http.StatusTooManyRequests, gin.H{
				"message":     "Nginx reload is cooling down",
				"retry_after": seconds,
			})
			return
		}
		c.JSON(http.StatusConflict, gin.H{
			"message": "another Nginx reload is already running",
		})
		return
	}

	attempted := false
	defer func() {
		gate.finish(dependencies.now(), attempted)
	}()

	// The module performs its own test and reload, but the gate still
	// serializes callers and a local reload keeps the configuration apply
	// lock, so a module-installed node cannot reload during a config write.
	if !remote {
		releaseApply, locked := dependencies.tryLockApply()
		if !locked {
			c.JSON(http.StatusConflict, gin.H{
				"message": "another Nginx configuration operation is already running",
			})
			return
		}
		defer releaseApply()
	}

	var moduleResult struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	}
	moduleErr := nodemodule.RunInto(c.Request.Context(), node, client, "nginx-control", "reload", nil, &moduleResult)
	if moduleErr == nil {
		attempted = true
		c.JSON(http.StatusOK, gin.H{"message": moduleResult.Output, "level": boolLevel(moduleResult.OK)})
		return
	}
	if remote {
		c.JSON(http.StatusBadGateway, gin.H{"message": moduleErr.Error()})
		return
	}

	testResult, reloadResult, ok := dependencies.tryTestAndReload()
	if !ok {
		c.JSON(http.StatusConflict, gin.H{
			"message": "another Nginx control operation is already running",
		})
		return
	}
	attempted = true

	if testResult.IsError() {
		testResult.RespError(c)
		return
	}
	reloadResult.Resp(c)
}

// TestConfig tests the nginx config
func TestConfig(c *gin.Context) {
	node, client, remote, ok := controlTarget(c)
	if !ok {
		return
	}
	var moduleResult struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	}
	moduleErr := nodemodule.RunInto(c.Request.Context(), node, client, "nginx-control", "test", nil, &moduleResult)
	if moduleErr == nil {
		c.JSON(http.StatusOK, nginx.NewTestConfigResult(moduleResult.Output, nil, nginx.TestScopeGlobal, ""))
		return
	}
	if remote {
		c.JSON(http.StatusBadGateway, gin.H{"message": moduleErr.Error()})
		return
	}
	lastResult := nginx.Control(nginx.TestConfig)
	result := nginx.NewTestConfigResult(lastResult.GetStdOut(), lastResult.GetStdErr(), nginx.TestScopeGlobal, "")
	c.JSON(http.StatusOK, result)
}

// TestConfigWithNamespace tests nginx config in isolated sandbox for a specific namespace
func TestConfigWithNamespace(c *gin.Context) {
	var req struct {
		NamespaceID uint64 `json:"namespace_id" form:"namespace_id"`
	}

	if !cosy.BindAndValid(c, &req) {
		return
	}

	testConfigWithNamespace(c, req.NamespaceID, defaultNamespaceTestConfigDependencies())
}

func testConfigWithNamespace(c *gin.Context, namespaceID uint64, dependencies namespaceTestConfigDependencies) {
	var namespaceInfo *nginx.NamespaceInfo
	var sitePaths []string
	var streamPaths []string

	if namespaceID > 0 {
		namespace, err := dependencies.findNamespace(namespaceID)
		if err != nil {
			cosy.ErrHandler(c, err)
			return
		}

		namespaceInfo = &nginx.NamespaceInfo{
			ID:         namespace.ID,
			Name:       namespace.Name,
			DeployMode: namespace.DeployMode,
		}

		sitePaths, err = dependencies.findSitePaths(namespaceID)
		if err != nil {
			cosy.ErrHandler(c, err)
			return
		}

		streamPaths, err = dependencies.findStreamPaths(namespaceID)
		if err != nil {
			cosy.ErrHandler(c, err)
			return
		}
	}

	result := dependencies.testConfig(namespaceInfo, sitePaths, streamPaths)
	c.JSON(http.StatusOK, buildNamespaceTestConfigResponse(namespaceID, len(sitePaths), len(streamPaths), result))
}

// Restart restarts the nginx
func Restart(c *gin.Context) {
	restart(c, nginx.StartRestart)
}

func restart(c *gin.Context, startRestart startRestartFunc) {
	node, client, remote, ok := controlTarget(c)
	if !ok {
		return
	}
	var moduleResult struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
	}
	moduleErr := nodemodule.RunInto(c.Request.Context(), node, client, "nginx-control", "restart", nil, &moduleResult)
	if moduleErr == nil {
		if !moduleResult.OK {
			c.JSON(http.StatusBadGateway, gin.H{"message": moduleResult.Output})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "ok", "control": gin.H{"state": "success"}})
		return
	}
	if remote {
		c.JSON(http.StatusBadGateway, gin.H{"message": moduleErr.Error()})
		return
	}
	var request restartRequest
	if err := c.ShouldBindJSON(&request); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{
			"message": "invalid restart request",
		})
		return
	}
	if request.OperationID != "" {
		if _, err := uuid.Parse(request.OperationID); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"message": "operation_id must be a valid UUID",
			})
			return
		}
	}

	operation, err := startRestart(request.OperationID)
	if err != nil {
		if errors.Is(err, nginx.ErrControlOperationRunning) {
			c.JSON(http.StatusConflict, gin.H{
				"message": "another Nginx control operation is already running",
				"control": nginx.GetControlOperation(),
			})
			return
		}
		cosy.ErrHandler(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "ok",
		"control": operation,
	})
}

// Status returns the status of the nginx
func Status(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		runtimeStatus(c)
		return
	}
	lastResult, operation := nginx.GetStatusSnapshot()

	running := nginx.IsRunning()

	c.JSON(http.StatusOK, gin.H{
		"running": running,
		"message": lastResult.GetOutput(),
		"level":   lastResult.GetLevel(),
		"control": operation,
	})
}

func runtimeAgent(c *gin.Context) (*agentclient.Client, bool) {
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return nil, false
	}
	return client, true
}

// controlTarget resolves the node a control action targets. The local node has
// no node and no client, so handlers run one code path for every node.
func controlTarget(c *gin.Context) (*model.Node, *agentclient.Client, bool, bool) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return nil, nil, false, false
	}
	return node, client, nodemodule.IsRemote(node), true
}

func runtimeStatus(c *gin.Context) {
	client, ok := runtimeAgent(c)
	if !ok {
		return
	}
	status, err := client.Status(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"running": status.Nginx.Running,
		"message": status.Nginx.Version,
		"level":   "success",
	})
}

func boolLevel(ok bool) int {
	if ok {
		return 1
	}
	return 4
}
