package modules

import (
	"net/http"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
)

func runtimeClient(c *gin.Context) (*model.Node, *agentclient.Client, bool) {
	if !nodecontext.IsRuntime(c) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "modules are only available for a runtime node"})
		return nil, nil, false
	}
	node, ok := nodecontext.Node(c)
	if !ok {
		c.JSON(http.StatusBadGateway, gin.H{"message": "runtime node context is missing"})
		return nil, nil, false
	}
	client, err := nodecontext.Agent(c)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"message": err.Error()})
		return nil, nil, false
	}
	return node, client, true
}
