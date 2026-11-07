package nginx

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentapi"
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

// remoteRestartRecord maps the caller's restart operation id to the operation
// the agent allocated, so the status poller sees a stable id.
type remoteRestartRecord struct {
	callerID  string
	agentID   string
	operation nginx.ControlOperation
	updated   time.Time
}

const (
	remoteRestartTTL     = 10 * time.Minute
	remoteRestartRefresh = 500 * time.Millisecond
)

var remoteRestarts = struct {
	sync.Mutex
	records map[uint64]remoteRestartRecord
}{records: make(map[uint64]remoteRestartRecord)}

func storeRemoteRestart(nodeID uint64, callerID string, operation agentapi.Operation) {
	remoteRestarts.Lock()
	remoteRestarts.records[nodeID] = remoteRestartRecord{
		callerID:  callerID,
		agentID:   operation.ID,
		operation: translateRemoteOperation(callerID, operation),
		updated:   time.Now(),
	}
	remoteRestarts.Unlock()
}

// translateRemoteOperation maps an agent operation snapshot onto the shape the
// frontend polls, keeping the caller's operation id.
func translateRemoteOperation(callerID string, operation agentapi.Operation) nginx.ControlOperation {
	action := operation.Action
	if action == "" {
		action = "restart"
	}
	level := 1
	if operation.State == "failed" {
		level = 4
	}
	return nginx.ControlOperation{
		ID:         callerID,
		Action:     action,
		State:      nginx.ControlOperationState(operation.State),
		StartedAt:  operation.StartedAt,
		FinishedAt: operation.FinishedAt,
		Message:    operation.Message,
		Level:      level,
		ExitCode:   operation.ExitCode,
	}
}

// remoteRestartControl returns the latest restart snapshot for a node. While
// the operation runs it refreshes the agent snapshot at a bounded rate, so a
// status poll does not become an extra round trip on every refresh.
func remoteRestartControl(ctx context.Context, node *model.Node, client *agentclient.Client) *nginx.ControlOperation {
	if node == nil || client == nil {
		return nil
	}
	return remoteRestartControlWith(ctx, node.ID, client.Operation)
}

// remoteRestartControlWith implements remoteRestartControl with an injectable
// fetch so the tracker can be tested without a live agent.
func remoteRestartControlWith(ctx context.Context, nodeID uint64, fetch func(context.Context, string) (*agentapi.Operation, error)) *nginx.ControlOperation {
	remoteRestarts.Lock()
	record, ok := remoteRestarts.records[nodeID]
	remoteRestarts.Unlock()
	if !ok {
		return nil
	}
	if record.operation.State == nginx.ControlOperationRunning && time.Since(record.updated) >= remoteRestartRefresh {
		snapshot, err := fetch(ctx, record.agentID)
		if err == nil {
			record.operation = translateRemoteOperation(record.callerID, *snapshot)
			record.updated = time.Now()
			remoteRestarts.Lock()
			remoteRestarts.records[nodeID] = record
			remoteRestarts.Unlock()
		}
	}
	if time.Since(record.updated) > remoteRestartTTL && record.operation.State != nginx.ControlOperationRunning {
		remoteRestarts.Lock()
		delete(remoteRestarts.records, nodeID)
		remoteRestarts.Unlock()
		return nil
	}
	operation := record.operation
	return &operation
}

// controlLevel maps an agent control result onto the local log level scale.
func controlLevel(result *agentapi.ControlResult) int {
	if result.OK {
		return 1
	}
	return 4
}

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
	_, client, remote, ok := controlTarget(c)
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

	// Nginx basic functions belong to the core, so a remote node runs its own
	// core reload. The gate still serializes callers here, and the local path
	// also holds the configuration apply lock so a reload never races a write.
	if remote {
		attempted = true
		result, err := client.Reload(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": result.Output, "level": controlLevel(result)})
		return
	}
	releaseApply, locked := dependencies.tryLockApply()
	if !locked {
		c.JSON(http.StatusConflict, gin.H{
			"message": "another Nginx configuration operation is already running",
		})
		return
	}
	defer releaseApply()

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
	_, client, remote, ok := controlTarget(c)
	if !ok {
		return
	}
	if remote {
		result, err := client.Test(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		testResult := nginx.NewTestConfigResult(result.Output, nil, nginx.TestScopeGlobal, "")
		if !result.OK && testResult.Level != nginx.Error {
			testResult.Level = nginx.Error
		}
		c.JSON(http.StatusOK, testResult)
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

	// A remote node runs its own core restart. The agent allocates the
	// operation id, so the controller remembers the caller's id and translates
	// every status snapshot back to it for the frontend poller.
	if remote {
		callerID := request.OperationID
		if callerID == "" {
			callerID = uuid.NewString()
		}
		agentOperation, err := client.Restart(c.Request.Context())
		if err != nil {
			var agentErr *agentclient.Error
			if errors.As(err, &agentErr) && agentErr.StatusCode == http.StatusConflict {
				c.JSON(http.StatusConflict, gin.H{
					"message": "another Nginx control operation is already running",
					"control": remoteRestartControl(c.Request.Context(), node, client),
				})
				return
			}
			c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
			return
		}
		storeRemoteRestart(node.ID, callerID, *agentOperation)
		c.JSON(http.StatusOK, gin.H{
			"message": "ok",
			"control": translateRemoteOperation(callerID, *agentOperation),
		})
		return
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
	node, client, err := nodemodule.Target(c)
	if err != nil || client == nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
		return
	}
	status, err := client.Status(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return
	}
	payload := gin.H{
		"running": status.Nginx.Running,
		"message": status.Nginx.Version,
		"level":   "success",
	}
	if control := remoteRestartControl(c.Request.Context(), node, client); control != nil {
		payload["control"] = control
	}
	c.JSON(http.StatusOK, payload)
}
