// Package nodecontext exposes the selected runtime node to controller
// handlers. Full nodes keep the existing proxy path: only a runtime agent is
// recorded here, because its requests are rendered locally by the controller.
package nodecontext

import (
	"errors"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodeexec"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

const runtimeNodeKey = "RuntimeNode"

// Set records the runtime node selected for this request.
func Set(c *gin.Context, node *model.Node) {
	if c == nil || node == nil {
		return
	}
	c.Set(runtimeNodeKey, node)
}

// Node returns the runtime node when one is selected.
func Node(c *gin.Context) (*model.Node, bool) {
	if c == nil {
		return nil, false
	}
	value, ok := c.Get(runtimeNodeKey)
	if !ok {
		return nil, false
	}
	node, ok := value.(*model.Node)
	return node, ok && node != nil
}

// IsRuntime reports whether the request targets a runtime agent.
func IsRuntime(c *gin.Context) bool {
	node, ok := Node(c)
	return ok && node.Kind == model.NodeKindRuntime
}

// Agent returns a client for the selected runtime node.
func Agent(c *gin.Context) (*agentclient.Client, error) {
	node, ok := Node(c)
	if !ok {
		return nil, errors.New("no runtime node is selected")
	}
	return agentclient.New(node)
}

// Target returns the executor target for the selected node.
func Target(c *gin.Context) (*nodeexec.Target, error) {
	node, ok := Node(c)
	if !ok {
		return nil, errors.New("no runtime node is selected")
	}
	return nodeexec.New(node)
}
