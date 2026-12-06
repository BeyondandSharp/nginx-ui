package cluster

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentnode"
	"github.com/0xJacky/Nginx-UI/internal/analytic"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// resetAgentNodeCaches isolates the two caches newNodeResponse reads.
func resetAgentNodeCaches(t *testing.T) {
	t.Helper()
	agentnode.ResetInfoCache()
	t.Cleanup(agentnode.ResetInfoCache)
}

func clearAnalyticNode(t *testing.T, nodeID uint64) {
	t.Helper()
	delete(analytic.NodeMap, nodeID)
	t.Cleanup(func() { delete(analytic.NodeMap, nodeID) })
}

func TestNodeResponseFallsBackToCachedAgentInfo(t *testing.T) {
	resetAgentNodeCaches(t)
	node := &model.Node{
		Model:   model.Model{ID: 901},
		Name:    "standalone-agent",
		URL:     "http://agent.example",
		Enabled: true,
	}
	clearAnalyticNode(t, node.ID)

	agentnode.RememberInfo(node, &agentnode.Info{
		AgentMode:     true,
		AgentProtocol: 2,
		ConfDir:       "/srv/nginx",
	})

	response := newNodeResponse(node)
	assert.True(t, response.AgentMode)
	assert.Equal(t, 2, response.AgentProtocol)
}

func TestNodeResponseFallsBackWhenAnalyticProtocolIsZero(t *testing.T) {
	resetAgentNodeCaches(t)
	node := &model.Node{
		Model:   model.Model{ID: 902},
		Name:    "standalone-agent",
		URL:     "http://agent.example",
		Enabled: true,
	}
	analytic.NodeMap[node.ID] = &analytic.Node{Node: node}
	t.Cleanup(func() { delete(analytic.NodeMap, node.ID) })

	agentnode.RememberInfo(node, &agentnode.Info{AgentMode: true, AgentProtocol: 2})
	response := newNodeResponse(node)
	assert.True(t, response.AgentMode)
	assert.Equal(t, 2, response.AgentProtocol)
}

func TestNodeResponseKeepsZeroWithoutAgentInfo(t *testing.T) {
	resetAgentNodeCaches(t)
	node := &model.Node{
		Model:   model.Model{ID: 903},
		Name:    "unknown-node",
		URL:     "http://node.example",
		Enabled: true,
	}
	clearAnalyticNode(t, node.ID)

	response := newNodeResponse(node)
	assert.False(t, response.AgentMode)
	assert.Zero(t, response.AgentProtocol)
}

func TestNodeResponsePrefersAnalyticAgentInfo(t *testing.T) {
	resetAgentNodeCaches(t)
	node := &model.Node{
		Model:   model.Model{ID: 904},
		Name:    "legacy-agent",
		URL:     "http://agent.example",
		Enabled: true,
	}
	analytic.NodeMap[node.ID] = &analytic.Node{
		Node: node,
		NodeInfo: analytic.NodeInfo{
			AgentMode:     true,
			AgentProtocol: 1,
		},
	}
	t.Cleanup(func() { delete(analytic.NodeMap, node.ID) })

	agentnode.RememberInfo(node, &agentnode.Info{AgentMode: true, AgentProtocol: 2})
	response := newNodeResponse(node)
	require.Equal(t, 1, response.AgentProtocol, "the polled analytic value wins")
	assert.True(t, response.AgentMode)
}
