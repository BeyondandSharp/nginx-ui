package agentnode

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/0xJacky/Nginx-UI/api/system"
	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/agentproto"
	"github.com/0xJacky/Nginx-UI/internal/agentupgrade"
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/internal/upgrader"
	"github.com/0xJacky/Nginx-UI/internal/version"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

// registerUpgradeRoutes registers the upgrade endpoints a standalone agent node
// cannot serve itself. The controller is the only source of agent binaries
// (the agent does not know a controller address and never fetches a release),
// so the release listing, the channel setting and the push flow are answered
// here.
//
// GET /api/upgrade/current is deliberately not registered: the agent
// implements it and the node proxy forwards it, which keeps the instance id
// changing with every agent boot (design/certs-logs-upgrade.md §4.3.6).
func registerUpgradeRoutes() {
	register := func(method, route string, handler gin.HandlerFunc) {
		agentnode.Register(method, route, agentnode.UICapUpgrade, handler)
	}
	register(http.MethodGet, "/api/upgrade/release", handleAgentRelease)
	register(http.MethodGet, "/api/upgrade/channel", handleAgentChannel)
	register(http.MethodPost, "/api/upgrade/channel", handleAgentChannelSave)
	register(http.MethodGet, "/api/upgrade/perform", handleAgentPerform)
}

// handleAgentRelease synthesises the answer the upgrade page expects from the
// controller-local release manifest. The shape is the one of the public
// release endpoint (version.TRelease + version.RuntimeInfo), so the page does
// not need a second code path; html_url is empty because a local release has
// no public page and the "View on GitHub" link must be hidden.
func handleAgentRelease(c *gin.Context) {
	if !EnsureCapability(c, agentproto.CapUpgrade) {
		return
	}
	node, ok := requireUpgradeNode(c)
	if !ok {
		return
	}

	catalog := agentupgrade.CatalogFor(settings.NodeSettings.AgentReleaseDir)
	facts, err := agentupgrade.ClientFor(node).NodeInfo(c.Request.Context())
	if err != nil {
		writeUpgradeError(c, err)
		return
	}
	if facts.RuntimeOS() == "" || facts.RuntimeArch() == "" {
		writeUpgradeError(c, &agentupgrade.RemoteError{
			Status:  http.StatusBadGateway,
			Message: fmt.Sprintf("agent node %s did not report its operating system and architecture", node.Name),
		})
		return
	}

	release, err := catalog.Resolve(agentupgrade.Selection{
		Channel: c.Query("channel"),
		Target:  c.Query("target"),
		OS:      facts.RuntimeOS(),
		Arch:    facts.RuntimeArch(),
	})
	if err != nil {
		writeUpgradeError(c, err)
		return
	}

	response := struct {
		version.TRelease
		version.RuntimeInfo
		// UpgradeAllowed tells the page whether the controller will accept
		// this upgrade. It is additive: the local instance and a full node
		// answer without the field. The same predicate guards the perform
		// endpoint, so the button and the backend cannot disagree.
		UpgradeAllowed bool `json:"upgrade_allowed"`
	}{
		TRelease: version.TRelease{
			TagName:     release.Version,
			Name:        release.Version,
			PublishedAt: release.BuiltAt,
			Body:        catalog.Notes(release),
			Prerelease:  release.Channel == agentupgrade.ChannelPrerelease,
			Type:        version.ReleaseType(release.Channel),
			HTMLURL:     "",
		},
		RuntimeInfo: version.RuntimeInfo{
			OS:         facts.RuntimeOS(),
			Arch:       facts.RuntimeArch(),
			ExPath:     facts.Runtime.ExPath,
			CurVersion: agentVersionInfo(facts),
			InDocker:   facts.Runtime.InDocker,
		},
		UpgradeAllowed: agentupgrade.UpgradeAllowed(node),
	}
	c.JSON(http.StatusOK, response)
}

// agentVersionInfo converts the agent version block to the response type the
// page reads. The agent version, not the controller build, is the "current
// version" of the selected node.
func agentVersionInfo(facts *agentupgrade.NodeInfo) *version.Info {
	info := &version.Info{Version: facts.CurrentVersion()}
	if facts.Runtime.CurVersion != nil {
		info.BuildId = facts.Runtime.CurVersion.BuildID
		info.TotalBuild = facts.Runtime.CurVersion.TotalBuild
		info.ShortHash = facts.Runtime.CurVersion.ShortHash
	}
	return info
}

// handleAgentChannel reuses the channel handlers of the local instance: the
// channel is a controller setting shared by every upgrade page.
func handleAgentChannel(c *gin.Context) {
	if !EnsureCapability(c, agentproto.CapUpgrade) {
		return
	}
	system.GetUpgradeChannel(c)
}

// handleAgentChannelSave reuses the channel save handler of the local
// instance.
func handleAgentChannelSave(c *gin.Context) {
	if !EnsureCapability(c, agentproto.CapUpgrade) {
		return
	}
	system.SaveUpgradeChannel(c)
}

// handleAgentPerform is the WebSocket the upgrade page opens. It streams the
// frames the page expects and drives agentupgrade.Perform:
//
//	{status: info, message: "Performing core upgrade"}   after the agent
//	                                                      accepted the binary
//	{status: info, message: "Upgrade completed"}         at the end
//
// A failure is sent as one error frame before the socket closes. The two
// literal messages are produced by agentupgrade.Perform in the required
// order.
func handleAgentPerform(c *gin.Context) {
	if !EnsureCapability(c, agentproto.CapUpgrade) {
		return
	}
	node, ok := requireUpgradeNode(c)
	if !ok {
		return
	}

	upgrade := websocket.Upgrader{CheckOrigin: middleware.CheckWebSocketOrigin}
	ws, err := upgrade.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return
	}
	defer ws.Close()

	writer := helper.NewSafeWebSocketWriter(ws)

	var control upgrader.Control
	if err := ws.ReadJSON(&control); err != nil {
		logger.Error(err)
		return
	}
	if control.TestCommitAndRestart {
		// The agent has no in-place test binary flow; ignore the debug flag
		// instead of failing the request (design §4.9 U7).
		logger.GetLogger().Warnw("Ignoring test_commit_and_restart on a standalone agent node",
			"node_id", node.ID)
	}

	// The upgrade must continue even if the browser closes the page: the agent
	// is already replacing and restarting itself, and an abandoned flow would
	// leave an unconfirmed or unrolled-back upgrade behind.
	ctx := context.WithoutCancel(c.Request.Context())
	startedAt := time.Now()
	catalog := agentupgrade.CatalogFor(settings.NodeSettings.AgentReleaseDir)

	result, err := agentupgrade.Perform(ctx, node, catalog, agentupgrade.Options{
		Channel: control.Channel,
		DryRun:  control.DryRun,
		OnInfo: func(message string) {
			_ = writer.WriteJSON(upgrader.CoreUpgradeResp{
				Status:  upgrader.UpgradeStatusInfo,
				Message: message,
			})
		},
		OnProgress: func(percent float64) {
			_ = writer.WriteJSON(upgrader.CoreUpgradeResp{
				Status:   upgrader.UpgradeStatusProgress,
				Progress: percent,
				Message:  "Uploading agent binary",
			})
		},
		OnWarning: func(message string) {
			logger.GetLogger().Warnw("Agent upgrade warning", "node_id", node.ID, "warning", message)
		},
	})
	if err != nil {
		message := agentupgrade.UserMessage(err)
		logger.GetLogger().Errorw("Agent upgrade failed",
			"node_id", node.ID,
			"duration", time.Since(startedAt),
			"error", err,
		)
		_ = writer.WriteJSON(upgrader.CoreUpgradeResp{
			Status:  upgrader.UpgradeStatusError,
			Message: message,
		})
		notification.Error("Agent Upgrade Error", message, upgradeDetails(node, result))
		return
	}
	if result.DryRun {
		return
	}

	logger.GetLogger().Infow("Agent upgrade completed",
		"node_id", node.ID,
		"from_version", result.FromVersion,
		"to_version", result.ToVersion,
		"sha256", result.SHA256,
		"duration", time.Since(startedAt),
	)
	notification.Success("Agent Upgrade Success",
		fmt.Sprintf("Agent node %s was upgraded from %s to %s",
			node.Name, result.FromVersion, result.ToVersion),
		upgradeDetails(node, result))
	for _, warning := range result.Warnings {
		notification.Warning("Agent Upgrade Nginx Warning", warning, upgradeDetails(node, result))
	}
}

// requireUpgradeNode returns the node the request was dispatched for.
func requireUpgradeNode(c *gin.Context) (*model.Node, bool) {
	node, ok := agentnode.NodeFromContext(c)
	if !ok {
		c.AbortWithStatusJSON(http.StatusNotImplemented, gin.H{
			"message": "this request is not served by an agent node",
		})
		return nil, false
	}
	return node, true
}

// writeUpgradeError relays an upgrade error. An agent answer keeps its status;
// a local manifest or verification error uses the cosy error shape.
func writeUpgradeError(c *gin.Context, err error) {
	var remote *agentupgrade.RemoteError
	if errors.As(err, &remote) && remote.Status != 0 {
		c.AbortWithStatusJSON(remote.Status, gin.H{"message": remote.Message})
		return
	}
	cosy.ErrHandler(c, err)
}

// upgradeDetails is the structured payload of the upgrade notification. It
// never contains the binary, only the upgrade identifiers and versions.
func upgradeDetails(node *model.Node, result *agentupgrade.Result) map[string]any {
	details := map[string]any{
		"node_id": node.ID,
		"node":    node.Name,
	}
	if result != nil {
		details["from_version"] = result.FromVersion
		details["to_version"] = result.ToVersion
		details["sha256"] = result.SHA256
		details["upgrade_id"] = result.UpgradeID
	}
	return details
}
