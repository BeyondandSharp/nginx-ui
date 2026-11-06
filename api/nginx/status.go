package nginx

// Implementation of GetDetailedStatus API
// This feature is designed to address Issue #850, providing Nginx load monitoring functionality similar to BT Panel
// Returns detailed Nginx status information, including request statistics, connections, worker processes, and other data

import (
	"net/http"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/collectorapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/performance"
	"github.com/gin-gonic/gin"
	"github.com/uozi-tech/cosy"
)

// PerformanceInfo stores Nginx performance-related information
type PerformanceInfo struct {
	// Basic status information
	performance.StubStatusData

	// Process-related information
	performance.NginxProcessInfo

	// Configuration information
	performance.NginxConfigInfo
}

// GetDetailStatus retrieves detailed Nginx status information
func GetDetailStatus(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		runtimeDetailStatus(c)
		return
	}
	response := performance.GetPerformanceDataContext(c.Request.Context())
	c.JSON(http.StatusOK, response)
}

// CheckStubStatus gets Nginx stub_status module status
func CheckStubStatus(c *gin.Context) {
	if snapshot, err := collectSnapshotFor(c); err == nil {
		c.JSON(http.StatusOK, performance.StubStatusInfo{
			Enabled: snapshot.StubStatus.Enabled,
			URL:     snapshot.StubStatus.URL,
		})
		return
	}
	if nodecontext.IsRuntime(c) {
		c.JSON(http.StatusBadGateway, gin.H{"message": "the node collector is unavailable"})
		return
	}
	stubStatus := performance.GetStubStatus()

	c.JSON(http.StatusOK, stubStatus)
}

// collectSnapshotFor returns one collector snapshot from the selected node. A
// local core reads its own module, a remote node asks that node.
func collectSnapshotFor(c *gin.Context) (*collectorapi.Snapshot, error) {
	node, client, err := nodemodule.Target(c)
	if err != nil {
		return nil, err
	}
	if !nodemodule.IsRemote(node) {
		return performance.LocalSnapshot(c.Request.Context())
	}
	if err := nodemodule.Ensure(c.Request.Context(), node, client, collectorapi.ModuleName); err != nil {
		return nil, err
	}
	return agentmodules.Collect(c.Request.Context(), client)
}

// ToggleStubStatus enables or disables stub_status module
func ToggleStubStatus(c *gin.Context) {
	if nodecontext.IsRuntime(c) {
		runtimeToggleStubStatus(c)
		return
	}
	var json struct {
		Enable bool `json:"enable"`
	}

	if !cosy.BindAndValid(c, &json) {
		return
	}

	stubStatus := performance.GetStubStatus()

	// If current status matches desired status, no action needed
	if stubStatus.Enabled == json.Enable {
		c.JSON(http.StatusOK, stubStatus)
		return
	}

	var err error
	if json.Enable {
		err = performance.EnableStubStatus()
	} else {
		err = performance.DisableStubStatus()
	}

	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}

	// Reload Nginx configuration
	reloadOutput, err := nginx.Reload()
	if err != nil {
		cosy.ErrHandler(c, err)
		return
	}
	if len(reloadOutput) > 0 && (strings.Contains(strings.ToLower(reloadOutput), "error") ||
		strings.Contains(strings.ToLower(reloadOutput), "failed")) {
		cosy.ErrHandler(c, cosy.WrapErrorWithParams(nginx.ErrReloadFailed, reloadOutput))
		return
	}

	// Check status after operation
	newStubStatus := performance.GetStubStatus()

	c.JSON(http.StatusOK, newStubStatus)
}
