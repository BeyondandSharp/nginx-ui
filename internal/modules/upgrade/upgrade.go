// Package upgrademodule keeps the core-owned upgrade execution.
//
// Release discovery, the running version and the upgrade channel moved into
// the upgrade controller artifact (cmd/plugins/upgrade and moduleapi). The
// WebSocket upgrade itself stays here because it runs internal/upgrader and
// restarts this process through risefront, so it must run inside the core.
package upgrademodule

import (
	"github.com/0xJacky/Nginx-UI/internal/helper"
	"github.com/0xJacky/Nginx-UI/internal/middleware"
	"github.com/0xJacky/Nginx-UI/internal/upgrader"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/uozi-tech/cosy/logger"
)

// upgradeInstanceID identifies this core process. The upgrade artifact reports
// it through GET /api/upgrade/current, which lets the UI detect the restart the
// core performs after a successful upgrade.
var upgradeInstanceID = uuid.NewString()

// InstanceID returns the process identifier of the running core.
func InstanceID() string {
	return upgradeInstanceID
}

const (
	UpgradeStatusInfo     = "info"
	UpgradeStatusError    = "error"
	UpgradeStatusProgress = "progress"
)

type CoreUpgradeResp struct {
	Status   string  `json:"status"`
	Progress float64 `json:"progress"`
	Message  string  `json:"message"`
}

// PerformCoreUpgrade is the core-owned WebSocket handler. The router registers
// it explicitly with the secure-session and demo guards; the upgrade artifact
// never claims this path.
func PerformCoreUpgrade(c *gin.Context) {
	var upGrader = websocket.Upgrader{
		CheckOrigin: middleware.CheckWebSocketOrigin,
	}
	// upgrade http to websocket
	ws, err := upGrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		logger.Error(err)
		return
	}
	defer ws.Close()

	wsWriter := helper.NewSafeWebSocketWriter(ws)

	var control upgrader.Control

	err = ws.ReadJSON(&control)

	if err != nil {
		logger.Error(err)
		return
	}
	if helper.InNginxUIOfficialDocker() && helper.DockerSocketExists() {
		upgrader.DockerUpgrade(wsWriter, &control)
	} else {
		upgrader.BinaryUpgrade(wsWriter, &control)
	}
}
