package agentupgrade

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientReadsTheUpgradeContract(t *testing.T) {
	withUpgradeSettings(t)
	database := newUpgradeTestDB(t)
	agent := newFakeUpgradeAgent()
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newPairedUpgradeNode(t, database, "router", server.URL)
	client := ClientFor(node)
	ctx := context.Background()

	facts, err := client.NodeInfo(ctx)
	require.NoError(t, err)
	assert.Equal(t, "linux", facts.RuntimeOS())
	assert.Equal(t, "arm64", facts.RuntimeArch())
	assert.Equal(t, testFromVersion, facts.CurrentVersion())
	require.NotNil(t, facts.Runtime.CurVersion)
	assert.Equal(t, "abc12345", facts.Runtime.CurVersion.ShortHash)

	preflight, err := client.Preflight(ctx)
	require.NoError(t, err)
	assert.Equal(t, testFromVersion, preflight.Version)
	assert.Equal(t, 1200, preflight.Nginx.PID)
	assert.True(t, preflight.Nginx.Running)
	assert.Contains(t, preflight.ServiceRestartCmd, "nginx-ui")
	assert.Nil(t, preflight.State)

	info, err := client.AgentInfo(ctx)
	require.NoError(t, err)
	assert.True(t, info.AgentMode)
	assert.Equal(t, 2, info.AgentProtocol)

	health, err := client.Health(ctx)
	require.NoError(t, err)
	assert.Equal(t, testFromVersion, health.Version)

	confirm, err := client.Confirm(ctx, "upgrade-id", testToVersion)
	require.NoError(t, err)
	assert.Equal(t, "confirmed", confirm.State)
	assert.Equal(t, 1200, confirm.Nginx.PID)

	require.NoError(t, client.Rollback(ctx, "upgrade-id"))
	assert.Equal(t, 1, agent.rollbackCalls)
	assert.Equal(t, "upgrade-id", agent.rollbackQuery.Get("upgrade_id"))
}

func TestClientConfirmVersionMismatchIsConflict(t *testing.T) {
	withUpgradeSettings(t)
	database := newUpgradeTestDB(t)
	agent := newFakeUpgradeAgent()
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newPairedUpgradeNode(t, database, "router", server.URL)

	_, err := ClientFor(node).Confirm(context.Background(), "upgrade-id", "v0.0.0")
	require.Error(t, err)
	var remote *RemoteError
	require.ErrorAs(t, err, &remote)
	assert.Equal(t, http.StatusConflict, remote.Status)
	assert.Equal(t, "version mismatch", remote.Message)
}

func TestClientRelaysAgentErrorAnswer(t *testing.T) {
	withUpgradeSettings(t)
	database := newUpgradeTestDB(t)
	agent := newFakeUpgradeAgent()
	agent.preflightStatus = http.StatusNotFound
	agent.preflightBody = `{"scope":"upgrade","code":40400,"message":"the node does not serve {0}","params":["upgrade"]}`
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	node := newPairedUpgradeNode(t, database, "router", server.URL)

	_, err := ClientFor(node).Preflight(context.Background())
	require.Error(t, err)
	var remote *RemoteError
	require.ErrorAs(t, err, &remote)
	assert.Equal(t, http.StatusNotFound, remote.Status)
	// The cosy parameter convention is expanded before the message is shown.
	assert.Equal(t, "the node does not serve upgrade", remote.Message)
}

func TestClientUnreachableAgent(t *testing.T) {
	withUpgradeSettings(t)
	database := newUpgradeTestDB(t)
	server := httptest.NewServer(newFakeUpgradeAgent())
	server.Close()
	node := newPairedUpgradeNode(t, database, "router", server.URL)

	_, err := ClientFor(node).NodeInfo(context.Background())
	require.Error(t, err)
	var remote *RemoteError
	require.ErrorAs(t, err, &remote)
	assert.Equal(t, http.StatusBadGateway, remote.Status)
	assert.Contains(t, remote.Message, "is unreachable")
}

func TestClientMissingNode(t *testing.T) {
	client := ClientFor((*model.Node)(nil))
	_, err := client.NodeInfo(context.Background())
	require.Error(t, err)
	var remote *RemoteError
	require.ErrorAs(t, err, &remote)
	assert.Equal(t, http.StatusBadGateway, remote.Status)
	assert.Contains(t, UserMessage(err), "not available")

	// A nil client must not panic on the same guard.
	var nilClient *Client
	_, err = nilClient.NodeInfo(context.Background())
	require.Error(t, err)
	require.ErrorAs(t, err, &remote)
	assert.Equal(t, http.StatusBadGateway, remote.Status)
}
