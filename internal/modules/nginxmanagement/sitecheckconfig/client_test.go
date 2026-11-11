package sitecheckconfig

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// moduleCall is one runner invocation.
type moduleCall struct {
	name   string
	action string
	params map[string]any
}

// fakeRunner answers module actions from fixed payloads and records the calls.
// The local seeder asks for db.status first; a non-zero record count keeps the
// test away from the real controller database.
type fakeRunner struct {
	mu        sync.Mutex
	calls     []moduleCall
	actions   map[string][]byte
	statusErr error
	actionErr error
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{actions: make(map[string][]byte)}
}

func (f *fakeRunner) Run(_ context.Context, _ *model.Node, _ *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, moduleCall{name: name, action: action, params: params})
	f.mu.Unlock()
	if action == nodeseed.ActionStatus {
		if f.statusErr != nil {
			return nil, f.statusErr
		}
		return []byte(`{"ok":true,"counts":{"sites":1}}`), nil
	}
	if f.actionErr != nil {
		return nil, f.actionErr
	}
	raw, ok := f.actions[action]
	if !ok {
		return nil, fmt.Errorf("unexpected action %s", action)
	}
	return raw, nil
}

func (f *fakeRunner) recorded() []moduleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]moduleCall(nil), f.calls...)
}

// newTestClient builds a client whose module activation is a counter.
func newTestClient(runner Runner, ensureErr error) (*Client, *int) {
	ensured := 0
	client := New(Dependencies{
		Runner: runner,
		EnsureModule: func(context.Context, *model.Node, *agentclient.Client, string) error {
			ensured++
			return ensureErr
		},
	})
	return client, &ensured
}

func TestListReturnsConfigs(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionList] = []byte(`{"ok":true,"configs":[{"id":3,"site_key":"k","site_name":"example.conf","index":2,"health_check_enabled":true}]}`)
	client, ensured := newTestClient(runner, nil)

	configs, err := client.List(context.Background())
	require.NoError(t, err)
	require.Len(t, configs, 1)
	require.Equal(t, uint64(3), configs[0].ID)
	require.Equal(t, "k", configs[0].SiteKey)
	require.Equal(t, uint64(2), configs[0].SiteIndex)
	require.True(t, configs[0].HealthCheckEnabled)
	require.Equal(t, 1, *ensured)

	calls := runner.recorded()
	require.Len(t, calls, 2, "the seeder checks db.status before the action")
	require.Equal(t, nodeseed.ActionStatus, calls[0].action)
	require.Equal(t, ActionList, calls[1].action)
	require.Equal(t, ModuleName, calls[1].name)
	require.Equal(t, nodeseed.LocalNodeKey, calls[1].params["node_key"])
}

func TestSaveSendsFullConfigAndReturnsStoredID(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionUpsert] = []byte(`{"ok":true,"config":{"id":7,"site_key":"k","site_name":"example.conf","site_index":5}}`)
	client, _ := newTestClient(runner, nil)
	config := &model.SiteConfig{
		SiteKey:    "k",
		SiteName:   "example.conf",
		SiteIndex:  5,
		Host:       "example.com:443",
		Port:       443,
		Scheme:     "https",
		DisplayURL: "https://example.com",
	}

	stored, err := client.Save(context.Background(), config)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, uint64(7), stored.ID, "the node database owns the row identity")

	calls := runner.recorded()
	sent := calls[len(calls)-1].params["config"].(*model.SiteConfig)
	require.Equal(t, config, sent)
	require.Equal(t, nodeseed.LocalNodeKey, calls[len(calls)-1].params["node_key"])
}

func TestSaveRequiresConfig(t *testing.T) {
	client, _ := newTestClient(newFakeRunner(), nil)
	_, err := client.Save(context.Background(), nil)
	require.ErrorContains(t, err, "site config is required")
}

func TestUpdateFieldsSendsIDAndPatch(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionUpdateFields] = []byte(`{"ok":true,"config":{"id":4,"site_key":"new-key","site_index":9}}`)
	client, _ := newTestClient(runner, nil)

	stored, err := client.UpdateFields(context.Background(), 4, map[string]any{"site_key": "new-key", "site_index": uint64(9)})
	require.NoError(t, err)
	require.Equal(t, uint64(4), stored.ID)
	require.Equal(t, "new-key", stored.SiteKey)

	calls := runner.recorded()
	last := calls[len(calls)-1]
	require.Equal(t, ActionUpdateFields, last.action)
	require.Equal(t, uint64(4), last.params["id"])
	fields := last.params["fields"].(map[string]any)
	require.Equal(t, "new-key", fields["site_key"])
	require.Equal(t, uint64(9), fields["site_index"])
}

func TestDeleteByIndexesSendsIndexes(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionDeleteIndexes] = []byte(`{"ok":true,"deleted":2}`)
	client, _ := newTestClient(runner, nil)

	deleted, err := client.DeleteByIndexes(context.Background(), []uint64{1, 2})
	require.NoError(t, err)
	require.EqualValues(t, 2, deleted)

	calls := runner.recorded()
	last := calls[len(calls)-1]
	require.Equal(t, ActionDeleteIndexes, last.action)
	require.Equal(t, []uint64{1, 2}, last.params["indexes"])
}

func TestDeleteAllReportsCount(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionDeleteAll] = []byte(`{"ok":true,"deleted":5}`)
	client, _ := newTestClient(runner, nil)

	deleted, err := client.DeleteAll(context.Background())
	require.NoError(t, err)
	require.EqualValues(t, 5, deleted)
	require.Equal(t, ActionDeleteAll, runner.recorded()[len(runner.recorded())-1].action)
}

func TestByIndexSendsIndex(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionByIndex] = []byte(`{"ok":true,"configs":[{"id":1,"site_index":4},{"id":2,"site_index":4}]}`)
	client, _ := newTestClient(runner, nil)

	configs, err := client.ByIndex(context.Background(), 4)
	require.NoError(t, err)
	require.Len(t, configs, 2)
	require.Equal(t, uint64(4), runner.recorded()[len(runner.recorded())-1].params["site_index"])
}

func TestResolveSiteIndexSendsNameAndPath(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionResolveIndex] = []byte(`{"ok":true,"id":11,"path":"/etc/nginx/sites-available/example.conf"}`)
	client, _ := newTestClient(runner, nil)

	id, err := client.ResolveSiteIndex(context.Background(), "example.conf", "/etc/nginx/sites-available/example.conf")
	require.NoError(t, err)
	require.Equal(t, uint64(11), id)

	last := runner.recorded()[len(runner.recorded())-1]
	require.Equal(t, ActionResolveIndex, last.action)
	require.Equal(t, "example.conf", last.params["site_name"])
	require.Equal(t, "/etc/nginx/sites-available/example.conf", last.params["path"])
}

func TestClientFailsWhenModuleCannotActivate(t *testing.T) {
	runner := newFakeRunner()
	client, ensured := newTestClient(runner, errors.New("module host is unavailable"))

	_, err := client.List(context.Background())
	require.ErrorContains(t, err, "activate "+ModuleName+" module")
	require.Equal(t, 1, *ensured)
	require.Empty(t, runner.recorded(), "no action runs without an active module")
}

func TestClientFailsWhenActionReportsFailure(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionList] = []byte(`{"ok":false,"error":"disk is full"}`)
	client, _ := newTestClient(runner, nil)

	_, err := client.List(context.Background())
	require.ErrorContains(t, err, "disk is full")
}

func TestClientFailsOnInvalidJSON(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionByIndex] = []byte("not json")
	client, _ := newTestClient(runner, nil)

	_, err := client.ByIndex(context.Background(), 1)
	require.ErrorContains(t, err, "decode "+ActionByIndex+" result")
}

func TestClientFailsWhenActionDoesNotReportOK(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionDeleteAll] = []byte(`{"deleted":1}`)
	client, _ := newTestClient(runner, nil)

	_, err := client.DeleteAll(context.Background())
	require.ErrorContains(t, err, "without ok")
}
