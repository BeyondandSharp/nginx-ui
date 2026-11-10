package nginx_log

import (
	"encoding/json"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/agentmodules"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

// logIndexModuleName is the node artifact that persists an access-log index on
// the local or remote node. The controller only sends the query; the index
// never leaves the node.
const logIndexModuleName = "log-index"

// runLogIndexRaw runs one index action on the selected node. A remote node
// installs the bundled artifact through the signed agent flow; the local full
// core installs the same artifact through its own module host. It returns false
// when the module cannot be installed, is disabled, or answers with an error.
func runLogIndexRaw(c *gin.Context, action string, params any) (json.RawMessage, bool) {
	encoded, err := json.Marshal(params)
	if err != nil {
		return nil, false
	}
	var wireParams map[string]any
	if json.Unmarshal(encoded, &wireParams) != nil {
		return nil, false
	}

	ctx := c.Request.Context()
	var node *model.Node
	var client *agentclient.Client
	if nodecontext.IsRuntime(c) {
		selected, selectedClient, targetErr := nodemodule.Target(c)
		if targetErr != nil {
			return nil, false
		}
		node, client = selected, selectedClient
		if _, err := agentmodules.EnsureByName(ctx, node, client, logIndexModuleName); err != nil {
			return nil, false
		}
	} else if err := nodemodule.Ensure(ctx, nil, nil, logIndexModuleName); err != nil {
		return nil, false
	}

	raw, err := nodemodule.Run(ctx, node, client, logIndexModuleName, action, wireParams)
	if err != nil {
		return nil, false
	}
	var failure struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &failure) == nil && failure.Error != "" {
		return nil, false
	}
	return raw, true
}

func runLogIndexAction(c *gin.Context, action string, params any, out any) bool {
	raw, ok := runLogIndexRaw(c, action, params)
	if !ok {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}
