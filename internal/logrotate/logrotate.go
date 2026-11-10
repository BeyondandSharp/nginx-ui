package logrotate

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/uozi-tech/cosy/logger"
)

// ModuleName is the node artifact that performs log rotation.
const ModuleName = "logrotate"

// ExecAll runs the configured logrotate command on the local node and every
// enabled runtime node. The controller no longer executes logrotate itself.
func ExecAll(ctx context.Context) {
	if !settings.LogrotateSettings.Enabled {
		return
	}
	cmd := strings.TrimSpace(settings.LogrotateSettings.CMD)
	if cmd == "" {
		return
	}
	logger.Info("logrotate start")
	defer logger.Info("logrotate end")

	run(ctx, nil, nil, cmd)
	db := model.UseDB()
	if db == nil {
		return
	}
	var nodes []model.Node
	if err := db.Where("enabled = ?", true).Find(&nodes).Error; err != nil {
		logger.Error(err)
		return
	}
	for i := range nodes {
		node := &nodes[i]
		if node.Kind != model.NodeKindRuntime {
			continue
		}
		client, err := agentclient.New(node)
		if err != nil {
			logger.Error(err)
			continue
		}
		run(ctx, node, client, cmd)
	}
}

func run(ctx context.Context, node *model.Node, client *agentclient.Client, cmd string) {
	if err := nodemodule.Ensure(ctx, node, client, ModuleName); err != nil {
		logger.Error(err)
		return
	}
	raw, err := nodemodule.Run(ctx, node, client, ModuleName, "logrotate.run", map[string]any{"cmd": cmd})
	if err != nil {
		logger.Error(err)
		return
	}
	var response struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || !response.OK {
		if err != nil {
			logger.Error(err)
		} else {
			logger.Error(response.Error)
		}
	}
}
