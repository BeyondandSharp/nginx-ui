package siteimport

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// navigationCall is one runner invocation of the navigation tests.
type navigationCall struct {
	name   string
	action string
	node   *model.Node
	client *agentclient.Client
	params map[string]any
}

// navigationRunner answers the navigation action and records the dispatch
// target, so the tests pin the node key and the node/client pass-through.
type navigationRunner struct {
	mu      sync.Mutex
	calls   []navigationCall
	payload []byte
	err     error
}

func (r *navigationRunner) Run(_ context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, navigationCall{name: name, action: action, node: node, client: client, params: params})
	r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	return r.payload, nil
}

func (r *navigationRunner) recorded() []navigationCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]navigationCall(nil), r.calls...)
}

// newNavigationClient builds a client whose module activation is a counter.
func newNavigationClient(runner Runner) (*Client, *int) {
	ensured := 0
	client := New(Dependencies{
		Runner: runner,
		EnsureModule: func(context.Context, *model.Node, *agentclient.Client, string) error {
			ensured++
			return nil
		},
	})
	return client, &ensured
}

const navigationPayload = `{"ok":true,"entries":[{"site_name":"example.com","path":"/etc/nginx/sites-available/example.com","url":"https://example.com","scheme":"https","host":"example.com","port":443,"status_code":200,"response_time_ms":12,"status":"online","last_checked":1700000000}]}`

func TestNavigationLocalNodeUsesLocalNodeKey(t *testing.T) {
	runner := &navigationRunner{payload: []byte(navigationPayload)}
	client, ensured := newNavigationClient(runner)

	entries, err := client.Navigation(context.Background(), nil, nil)
	require.NoError(t, err)
	require.Equal(t, 1, *ensured, "the module is activated first")

	calls := runner.recorded()
	require.Len(t, calls, 1)
	call := calls[0]
	require.Equal(t, ModuleName, call.name)
	require.Equal(t, ActionNavigationList, call.action)
	require.Nil(t, call.node)
	require.Nil(t, call.client)
	require.Equal(t, "0", call.params["node_key"])

	require.Len(t, entries, 1)
	entry := entries[0]
	require.Equal(t, "example.com", entry.SiteName)
	require.Equal(t, "/etc/nginx/sites-available/example.com", entry.Path)
	require.Equal(t, "https://example.com", entry.URL)
	require.Equal(t, "https", entry.Scheme)
	require.Equal(t, "example.com", entry.Host)
	require.Equal(t, 443, entry.Port)
	require.Equal(t, 200, entry.StatusCode)
	require.Equal(t, int64(12), entry.ResponseTimeMS)
	require.Equal(t, "online", entry.Status)
	require.Equal(t, int64(1700000000), entry.LastChecked)
	require.Empty(t, entry.Error)
}

func TestNavigationRuntimeNodeUsesNodeIDAndTarget(t *testing.T) {
	runner := &navigationRunner{payload: []byte(`{"ok":true,"entries":[]}`)}
	client, _ := newNavigationClient(runner)
	node := &model.Node{Model: model.Model{ID: 7}, Kind: model.NodeKindRuntime}
	agentClient := &agentclient.Client{}

	entries, err := client.Navigation(context.Background(), node, agentClient)
	require.NoError(t, err)
	require.Empty(t, entries)
	require.NotNil(t, entries, "an empty node navigation is an empty list, not nil")

	calls := runner.recorded()
	require.Len(t, calls, 1)
	require.Same(t, node, calls[0].node)
	require.Same(t, agentClient, calls[0].client)
	require.Equal(t, "7", calls[0].params["node_key"])
}

func TestNavigationRuntimeNodeRequiresID(t *testing.T) {
	runner := &navigationRunner{payload: []byte(navigationPayload)}
	client, _ := newNavigationClient(runner)

	_, err := client.Navigation(context.Background(), &model.Node{Kind: model.NodeKindRuntime}, nil)
	require.ErrorContains(t, err, "runtime node id is required")
	require.Empty(t, runner.recorded(), "an unusable node must not reach the module")
}

func TestNavigationPropagatesModuleFailure(t *testing.T) {
	runner := &navigationRunner{payload: []byte(`{"ok":false,"error":"navigation probe unavailable"}`)}
	client, _ := newNavigationClient(runner)

	_, err := client.Navigation(context.Background(), nil, nil)
	require.ErrorContains(t, err, "navigation probe unavailable")
}

func TestNavigationPropagatesRunnerError(t *testing.T) {
	runner := &navigationRunner{err: errors.New("module worker stopped")}
	client, _ := newNavigationClient(runner)

	_, err := client.Navigation(context.Background(), nil, nil)
	require.ErrorContains(t, err, "module worker stopped")
}

func TestNavigationRequiresOK(t *testing.T) {
	runner := &navigationRunner{payload: []byte(`{"entries":[]}`)}
	client, _ := newNavigationClient(runner)

	_, err := client.Navigation(context.Background(), nil, nil)
	require.ErrorContains(t, err, "did not report ok")
}
