package ingresssite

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
// The local seeder asks for db.status first; a non-zero site count keeps the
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

func TestUpsertSiteRunsNodeAction(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionUpsert] = []byte(`{"ok":true,"id":3,"path":"/etc/nginx/sites-available/ingress-demo"}`)
	client, ensured := newTestClient(runner, nil)

	site, err := client.UpsertSite(context.Background(), "/etc/nginx/sites-available/ingress-demo", 5, "ingress:demo")
	require.NoError(t, err)
	require.Equal(t, uint64(3), site.ID)
	require.Equal(t, "/etc/nginx/sites-available/ingress-demo", site.Path)
	require.Equal(t, 1, *ensured)

	calls := runner.recorded()
	require.Len(t, calls, 2, "the seeder checks db.status before the action")
	require.Equal(t, nodeseed.ActionStatus, calls[0].action)
	require.Equal(t, ActionUpsert, calls[1].action)
	require.Equal(t, ModuleName, calls[1].name)
	require.Equal(t, nodeseed.LocalNodeKey, calls[1].params["node_key"])
	require.Equal(t, "/etc/nginx/sites-available/ingress-demo", calls[1].params["path"])
	require.Equal(t, uint64(5), calls[1].params["namespace_id"])
	require.Equal(t, "ingress:demo", calls[1].params["managed_by"])
}

func TestGetSiteReturnsRow(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionGetByPath] = []byte(`{"ok":true,"site":{"id":4,"path":"/x","namespace_id":7,"managed_by":"ingress:x"}}`)
	client, _ := newTestClient(runner, nil)

	site, err := client.GetSite(context.Background(), "/x")
	require.NoError(t, err)
	require.Equal(t, uint64(4), site.ID)
	require.Equal(t, "/x", site.Path)
	require.Equal(t, uint64(7), site.NamespaceID)
	require.Equal(t, "ingress:x", site.ManagedBy)
}

func TestGetSiteMapsNotFound(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionGetByPath] = []byte(`{"ok":false,"error":"site not found: /x","code":"site_not_found"}`)
	client, _ := newTestClient(runner, nil)

	_, err := client.GetSite(context.Background(), "/x")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrSiteNotFound)
}

func TestDeleteSiteReportsDeleted(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionDeleteByPath] = []byte(`{"ok":true,"deleted":1}`)
	client, _ := newTestClient(runner, nil)

	deleted, err := client.DeleteSite(context.Background(), "/x", "ingress:x")
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)

	calls := runner.recorded()
	require.Equal(t, ActionDeleteByPath, calls[len(calls)-1].action)
	require.Equal(t, "/x", calls[len(calls)-1].params["path"])
	require.Equal(t, "ingress:x", calls[len(calls)-1].params["managed_by"])
}

func TestClientFailsWhenModuleCannotActivate(t *testing.T) {
	runner := newFakeRunner()
	client, ensured := newTestClient(runner, errors.New("module host is unavailable"))

	_, err := client.UpsertSite(context.Background(), "/x", 0, "ingress:x")
	require.ErrorContains(t, err, "activate "+ModuleName+" module")
	require.Equal(t, 1, *ensured)
	require.Empty(t, runner.recorded(), "no action runs without an active module")
}

func TestClientFailsWhenSeedFails(t *testing.T) {
	runner := newFakeRunner()
	runner.statusErr = errors.New("node database is unavailable")
	client, _ := newTestClient(runner, nil)

	_, err := client.UpsertSite(context.Background(), "/x", 0, "ingress:x")
	require.ErrorContains(t, err, "seed local node database")
	require.ErrorContains(t, err, "node database is unavailable")
}

func TestClientFailsWhenActionReportsFailure(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionUpsert] = []byte(`{"ok":false,"error":"disk is full"}`)
	client, _ := newTestClient(runner, nil)

	_, err := client.UpsertSite(context.Background(), "/x", 0, "ingress:x")
	require.ErrorContains(t, err, "disk is full")
}

func TestClientFailsWhenActionRunnerErrors(t *testing.T) {
	runner := newFakeRunner()
	runner.actionErr = errors.New("module worker exited")
	client, _ := newTestClient(runner, nil)

	_, err := client.DeleteSite(context.Background(), "/x", "ingress:x")
	require.ErrorContains(t, err, "run "+ActionDeleteByPath+" on node 0")
	require.ErrorContains(t, err, "module worker exited")
}
