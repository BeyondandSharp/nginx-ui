package siteimport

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

func TestImportRunsLocalNodeAction(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionImport] = []byte(`{"ok":true,"site":{"id":3,"path":"/etc/nginx/sites-available/imported.example","namespace_id":5,"description":"imported from edge","managed_by":""}}`)
	client, ensured := newTestClient(runner, nil)

	request := ImportRequest{
		Name:        "imported.example",
		Content:     "server { listen 80; }\n",
		Enabled:     true,
		NamespaceID: 5,
		Description: "imported from edge",
		SyncNodeID:  3,
	}
	site, err := client.Import(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, uint64(3), site.ID)
	require.Equal(t, "/etc/nginx/sites-available/imported.example", site.Path)
	require.Equal(t, uint64(5), site.NamespaceID)
	require.Equal(t, "imported from edge", site.Description)
	require.Empty(t, site.ManagedBy)
	require.Equal(t, 1, *ensured)

	calls := runner.recorded()
	require.Len(t, calls, 2, "the seeder checks db.status before the action")
	require.Equal(t, nodeseed.ActionStatus, calls[0].action)
	require.Equal(t, ActionImport, calls[1].action)
	require.Equal(t, ModuleName, calls[1].name)
	require.Equal(t, nodeseed.LocalNodeKey, calls[1].params["node_key"])
	require.Equal(t, request.Name, calls[1].params["name"])
	require.Equal(t, request.Content, calls[1].params["content"])
	require.Equal(t, request.Enabled, calls[1].params["enabled"])
	require.Equal(t, request.NamespaceID, calls[1].params["namespace_id"])
	require.Equal(t, request.Description, calls[1].params["description"])
	require.Equal(t, request.SyncNodeID, calls[1].params["sync_node_id"])
}

func TestImportMapsRefusalCodes(t *testing.T) {
	cases := []struct {
		code string
		want error
	}{
		{CodeInvalidName, ErrInvalidName},
		{CodeInvalidContent, ErrInvalidContent},
		{CodeImportConflict, ErrImportConflict},
		{CodeManagedByIngress, ErrManagedByIngress},
	}
	for _, test := range cases {
		t.Run(test.code, func(t *testing.T) {
			runner := newFakeRunner()
			runner.actions[ActionImport] = []byte(fmt.Sprintf(`{"ok":false,"error":"refused","code":%q}`, test.code))
			client, _ := newTestClient(runner, nil)

			_, err := client.Import(context.Background(), ImportRequest{Name: "x", Content: "server {}"})
			require.ErrorIs(t, err, test.want)
			require.ErrorContains(t, err, "refused")
		})
	}
}

func TestImportFailsWithoutOK(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionImport] = []byte(`{"site":{"id":1}}`)
	client, _ := newTestClient(runner, nil)

	_, err := client.Import(context.Background(), ImportRequest{Name: "x", Content: "server {}"})
	require.ErrorContains(t, err, "without ok")
}

func TestImportFailsOnInvalidJSON(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionImport] = []byte("not json")
	client, _ := newTestClient(runner, nil)

	_, err := client.Import(context.Background(), ImportRequest{Name: "x", Content: "server {}"})
	require.ErrorContains(t, err, "decode "+ActionImport+" result")
}

func TestInventoryRunsLocalNodeActionWithoutSeeding(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionInventory] = []byte(`{"ok":true,"entries":[{"name":"example.com","path":"/etc/nginx/sites-available/example.com","enabled":true,"kind":"site"}]}`)
	client, ensured := newTestClient(runner, nil)

	entries, err := client.Inventory(context.Background())
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, Entry{
		Name:    "example.com",
		Path:    "/etc/nginx/sites-available/example.com",
		Enabled: true,
		Kind:    "site",
	}, entries[0])
	require.Equal(t, 1, *ensured)

	calls := runner.recorded()
	require.Len(t, calls, 1, "an inventory read does not seed the node database")
	require.Equal(t, ActionInventory, calls[0].action)
	require.Equal(t, nodeseed.LocalNodeKey, calls[0].params["node_key"])
}

func TestInventoryReportsEmptyList(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionInventory] = []byte(`{"ok":true}`)
	client, _ := newTestClient(runner, nil)

	entries, err := client.Inventory(context.Background())
	require.NoError(t, err)
	require.NotNil(t, entries)
	require.Empty(t, entries)
}

func TestClientFailsWhenModuleCannotActivate(t *testing.T) {
	runner := newFakeRunner()
	client, ensured := newTestClient(runner, errors.New("module host is unavailable"))

	_, err := client.Import(context.Background(), ImportRequest{Name: "x", Content: "server {}"})
	require.ErrorContains(t, err, "activate "+ModuleName+" module")
	require.Equal(t, 1, *ensured)
	require.Empty(t, runner.recorded(), "no action runs without an active module")
}

func TestClientFailsWhenSeedFails(t *testing.T) {
	runner := newFakeRunner()
	runner.statusErr = errors.New("node database is unavailable")
	client, _ := newTestClient(runner, nil)

	_, err := client.Import(context.Background(), ImportRequest{Name: "x", Content: "server {}"})
	require.ErrorContains(t, err, "seed local node database")
	require.ErrorContains(t, err, "node database is unavailable")
}

func TestClientFailsWhenActionRunnerErrors(t *testing.T) {
	runner := newFakeRunner()
	runner.actionErr = errors.New("module worker exited")
	client, _ := newTestClient(runner, nil)

	_, err := client.Import(context.Background(), ImportRequest{Name: "x", Content: "server {}"})
	require.ErrorContains(t, err, "run "+ActionImport+" on node 0")
	require.ErrorContains(t, err, "module worker exited")
}

func TestNilClientFails(t *testing.T) {
	var client *Client
	_, err := client.Inventory(context.Background())
	require.ErrorContains(t, err, "site import client is nil")
}

func TestImportSnippetRunsLocalNodeAction(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionSnippetImport] = []byte(`{"ok":true,"name":"imported.conf"}`)
	client, ensured := newTestClient(runner, nil)

	request := SnippetImportRequest{Name: "imported.conf", Content: "# imported snippet\n"}
	snippet, err := client.ImportSnippet(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, Snippet{Name: "imported.conf"}, snippet)
	require.Equal(t, 1, *ensured)

	calls := runner.recorded()
	require.Len(t, calls, 2, "the seeder checks db.status before the action")
	require.Equal(t, nodeseed.ActionStatus, calls[0].action)
	require.Equal(t, ActionSnippetImport, calls[1].action)
	require.Equal(t, ModuleName, calls[1].name)
	require.Equal(t, nodeseed.LocalNodeKey, calls[1].params["node_key"])
	require.Equal(t, request.Name, calls[1].params["name"])
	require.Equal(t, request.Content, calls[1].params["content"])
}

func TestImportStreamRunsLocalNodeAction(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionStreamImport] = []byte(`{"ok":true,"stream":{"id":9,"path":"/etc/nginx/streams-available/imported.conf","namespace_id":5}}`)
	client, _ := newTestClient(runner, nil)

	request := StreamImportRequest{
		Name:        "imported.conf",
		Content:     "server { listen 9100; }\n",
		Enabled:     true,
		NamespaceID: 5,
		SyncNodeID:  3,
	}
	stream, err := client.ImportStream(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, Stream{ID: 9, Path: "/etc/nginx/streams-available/imported.conf", NamespaceID: 5}, stream)

	calls := runner.recorded()
	require.Len(t, calls, 2)
	require.Equal(t, ActionStreamImport, calls[1].action)
	require.Equal(t, request.Name, calls[1].params["name"])
	require.Equal(t, request.Content, calls[1].params["content"])
	require.Equal(t, request.Enabled, calls[1].params["enabled"])
	require.Equal(t, request.NamespaceID, calls[1].params["namespace_id"])
	require.Equal(t, request.SyncNodeID, calls[1].params["sync_node_id"])
}

func TestImportAccessListRunsLocalNodeAction(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionAccessListImport] = []byte(`{"ok":true,"access_list":{"id":4,"name":"Office","slug":"office","fallback":"deny","rules":[{"type":"allow","value":"10.0.0.0/8","note":"LAN"}]}}`)
	client, _ := newTestClient(runner, nil)

	rules := []model.AccessRule{{Type: model.AccessRuleAllow, Value: "10.0.0.0/8", Note: "LAN"}}
	request := AccessListImportRequest{
		Slug:     "office",
		Content:  "# rendered access list\n",
		Name:     "Office",
		Fallback: model.AccessFallbackDeny,
		Rules:    rules,
	}
	list, err := client.ImportAccessList(context.Background(), request)
	require.NoError(t, err)
	require.Equal(t, AccessList{
		ID: 4, Name: "Office", Slug: "office", Fallback: model.AccessFallbackDeny, Rules: rules,
	}, list)

	calls := runner.recorded()
	require.Len(t, calls, 2)
	require.Equal(t, ActionAccessListImport, calls[1].action)
	require.Equal(t, request.Slug, calls[1].params["slug"])
	require.Equal(t, request.Content, calls[1].params["content"])
	require.Equal(t, request.Name, calls[1].params["name"])
	require.Equal(t, request.Fallback, calls[1].params["fallback"])
	require.Equal(t, request.Rules, calls[1].params["rules"])
}

func TestResourceImportsMapRefusalCodes(t *testing.T) {
	cases := []struct {
		name   string
		action string
		code   string
		want   error
		call   func(context.Context, *Client) error
	}{
		{
			name: "snippet invalid name", action: ActionSnippetImport, code: CodeSnippetInvalidName, want: ErrInvalidSnippetName,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportSnippet(ctx, SnippetImportRequest{Name: "x", Content: "# x"})
				return err
			},
		},
		{
			name: "snippet empty content", action: ActionSnippetImport, code: CodeSnippetInvalidContent, want: ErrInvalidSnippetContent,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportSnippet(ctx, SnippetImportRequest{Name: "x", Content: "# x"})
				return err
			},
		},
		{
			name: "snippet conflict", action: ActionSnippetImport, code: CodeSnippetImportConflict, want: ErrSnippetImportConflict,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportSnippet(ctx, SnippetImportRequest{Name: "x", Content: "# x"})
				return err
			},
		},
		{
			name: "stream invalid name", action: ActionStreamImport, code: CodeStreamInvalidName, want: ErrInvalidStreamName,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportStream(ctx, StreamImportRequest{Name: "x", Content: "server {}"})
				return err
			},
		},
		{
			name: "stream empty content", action: ActionStreamImport, code: CodeStreamInvalidContent, want: ErrInvalidStreamContent,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportStream(ctx, StreamImportRequest{Name: "x", Content: "server {}"})
				return err
			},
		},
		{
			name: "stream conflict", action: ActionStreamImport, code: CodeStreamImportConflict, want: ErrStreamImportConflict,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportStream(ctx, StreamImportRequest{Name: "x", Content: "server {}"})
				return err
			},
		},
		{
			name: "access list invalid slug", action: ActionAccessListImport, code: CodeAccessListInvalidSlug, want: ErrAccessListInvalidSlug,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportAccessList(ctx, AccessListImportRequest{Slug: "x", Content: "# x"})
				return err
			},
		},
		{
			name: "access list empty content", action: ActionAccessListImport, code: CodeAccessListInvalidContent, want: ErrAccessListInvalidContent,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportAccessList(ctx, AccessListImportRequest{Slug: "x", Content: "# x"})
				return err
			},
		},
		{
			name: "access list conflict", action: ActionAccessListImport, code: CodeAccessListImportConflict, want: ErrAccessListImportConflict,
			call: func(ctx context.Context, c *Client) error {
				_, err := c.ImportAccessList(ctx, AccessListImportRequest{Slug: "x", Content: "# x"})
				return err
			},
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			runner := newFakeRunner()
			runner.actions[test.action] = []byte(fmt.Sprintf(`{"ok":false,"error":"refused","code":%q}`, test.code))
			client, _ := newTestClient(runner, nil)

			err := test.call(context.Background(), client)
			require.ErrorIs(t, err, test.want)
			require.ErrorContains(t, err, "refused")
		})
	}
}

func TestResourceImportsFailWithoutOK(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionSnippetImport] = []byte(`{"name":"x"}`)
	runner.actions[ActionStreamImport] = []byte(`{"stream":{"id":1}}`)
	runner.actions[ActionAccessListImport] = []byte(`{"access_list":{"id":1}}`)
	client, _ := newTestClient(runner, nil)
	ctx := context.Background()

	_, err := client.ImportSnippet(ctx, SnippetImportRequest{Name: "x", Content: "# x"})
	require.ErrorContains(t, err, "without ok")
	_, err = client.ImportStream(ctx, StreamImportRequest{Name: "x", Content: "server {}"})
	require.ErrorContains(t, err, "without ok")
	_, err = client.ImportAccessList(ctx, AccessListImportRequest{Slug: "x", Content: "# x"})
	require.ErrorContains(t, err, "without ok")
}

func TestResourceImportsFailOnInvalidJSON(t *testing.T) {
	runner := newFakeRunner()
	runner.actions[ActionSnippetImport] = []byte("not json")
	runner.actions[ActionStreamImport] = []byte("not json")
	runner.actions[ActionAccessListImport] = []byte("not json")
	client, _ := newTestClient(runner, nil)
	ctx := context.Background()

	_, err := client.ImportSnippet(ctx, SnippetImportRequest{Name: "x", Content: "# x"})
	require.ErrorContains(t, err, "decode "+ActionSnippetImport+" result")
	_, err = client.ImportStream(ctx, StreamImportRequest{Name: "x", Content: "server {}"})
	require.ErrorContains(t, err, "decode "+ActionStreamImport+" result")
	_, err = client.ImportAccessList(ctx, AccessListImportRequest{Slug: "x", Content: "# x"})
	require.ErrorContains(t, err, "decode "+ActionAccessListImport+" result")
}
