package nodesnapshot

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newControllerDB opens a throwaway controller database and registers it as the
// process-wide model database. The tests in this package do not run in
// parallel because model.Use is process-wide.
func newControllerDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "controller.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(
		&model.Namespace{}, &model.Site{}, &model.Stream{},
		&model.AccessList{}, &model.UpstreamConfig{}, &model.Cert{},
		&model.SiteConfig{}, &model.SiteHealthAlertState{},
	))
	model.Use(db)
	t.Cleanup(func() { model.Use(nil) })
	return db
}

// recordingRunner is a fake module runner.
type recordingRunner struct {
	statusResult string
	snapshot     string
	snapshotErr  error
	actions      []string
	params       []map[string]any
}

func (r *recordingRunner) Run(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	r.params = append(r.params, params)
	switch action {
	case nodeseed.ActionStatus:
		return []byte(r.statusResult), nil
	case nodeseed.ActionSeed:
		return []byte(`{"ok":true}`), nil
	case ActionSnapshot:
		if r.snapshotErr != nil {
			return nil, r.snapshotErr
		}
		return []byte(r.snapshot), nil
	default:
		return nil, errors.New("unexpected action " + action)
	}
}

// recordingEnsure records the module activation calls.
type recordingEnsure struct {
	calls  int
	name   string
	node   *model.Node
	client *agentclient.Client
	err    error
}

func (e *recordingEnsure) ensure(_ context.Context, node *model.Node, client *agentclient.Client, name string) error {
	e.calls++
	e.name = name
	e.node = node
	e.client = client
	return e.err
}

const snapshotJSON = `{"ok":true,"sites":[{"id":1,"path":"sites-available/example.com","description":"example","advanced":true,"namespace_id":5,"sync_node_ids":[7],"remote_enabled":true,"managed_by":"ingress:demo"}],"streams":[],"access_lists":[],"upstream_configs":[]}`

func newTestClient(runner Runner, ensure EnsureModule) *Client {
	return New(Dependencies{Runner: runner, EnsureModule: ensure})
}

// readLocal reads the local full core snapshot in a test.
func readLocal(client *Client) (Snapshot, error) {
	node, agent := LocalNode()
	return client.Snapshot(context.Background(), node, agent)
}

func TestSnapshotLocalSeedsAndReads(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Site{Path: "sites-available/local"}).Error)

	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{"sites":0}}`,
		snapshot:     snapshotJSON,
	}
	ensure := &recordingEnsure{}
	client := newTestClient(runner, ensure.ensure)

	snapshot, err := readLocal(client)
	require.NoError(t, err)
	require.True(t, snapshot.OK)
	require.Len(t, snapshot.Sites, 1)
	require.Equal(t, uint64(1), snapshot.Sites[0].ID)
	require.Equal(t, "sites-available/example.com", snapshot.Sites[0].Path)
	require.Equal(t, "example", snapshot.Sites[0].Description)
	require.True(t, snapshot.Sites[0].Advanced)
	require.Equal(t, uint64(5), snapshot.Sites[0].NamespaceID)
	require.Equal(t, []uint64{7}, snapshot.Sites[0].SyncNodeIDs)
	require.True(t, snapshot.Sites[0].RemoteEnabled)
	require.Equal(t, "ingress:demo", snapshot.Sites[0].ManagedBy)

	require.Equal(t, 1, ensure.calls)
	require.Equal(t, ModuleName, ensure.name)
	require.Nil(t, ensure.node)
	require.Nil(t, ensure.client)
	require.Equal(t, []string{nodeseed.ActionStatus, nodeseed.ActionSeed, ActionSnapshot}, runner.actions)
	require.Equal(t, nodeseed.LocalNodeKey, runner.params[2]["node_key"])
}

func TestSnapshotLocalSkipsPopulatedSeed(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{"sites":2}}`,
		snapshot:     snapshotJSON,
	}
	ensure := &recordingEnsure{}
	client := newTestClient(runner, ensure.ensure)

	_, err := client.Snapshot(context.Background(), nil, nil)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionSnapshot}, runner.actions,
		"a populated node database is not seeded again")
	require.Equal(t, 1, ensure.calls)
}

func TestSnapshotRuntimeNodeUsesItsNodeKey(t *testing.T) {
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{"sites":1}}`,
		snapshot:     snapshotJSON,
	}
	ensure := &recordingEnsure{}
	client := newTestClient(runner, ensure.ensure)
	node := &model.Node{Model: model.Model{ID: 7}, Name: "edge", Kind: model.NodeKindRuntime}

	snapshot, err := client.Snapshot(context.Background(), node, nil)
	require.NoError(t, err)
	require.True(t, snapshot.OK)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionSnapshot}, runner.actions)
	require.Equal(t, "7", runner.params[1]["node_key"])
	require.Equal(t, 1, ensure.calls)
	require.Equal(t, node, ensure.node)
}

func TestSnapshotFailsWhenModuleIsUnavailable(t *testing.T) {
	runner := &recordingRunner{}
	ensure := &recordingEnsure{err: errors.New("module not installed")}
	client := newTestClient(runner, ensure.ensure)

	_, err := readLocal(client)
	require.ErrorContains(t, err, "module not installed")
	require.Empty(t, runner.actions, "no action may run without the module")
}

func TestSnapshotFailsWhenSeedIsUnavailable(t *testing.T) {
	runner := &recordingRunner{statusResult: `{"ok":false,"error":"node database unavailable"}`}
	client := newTestClient(runner, (&recordingEnsure{}).ensure)

	_, err := readLocal(client)
	require.ErrorContains(t, err, "node database unavailable")
	require.Equal(t, []string{nodeseed.ActionStatus}, runner.actions)
}

func TestSnapshotFailsOnActionError(t *testing.T) {
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{"sites":1}}`,
		snapshot:     `{"ok":false,"error":"snapshot failed"}`,
	}
	client := newTestClient(runner, (&recordingEnsure{}).ensure)

	_, err := readLocal(client)
	require.ErrorContains(t, err, "snapshot failed")
}

func TestSnapshotFailsOnInvalidJSON(t *testing.T) {
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{"sites":1}}`,
		snapshot:     "not json",
	}
	client := newTestClient(runner, (&recordingEnsure{}).ensure)

	_, err := readLocal(client)
	require.ErrorContains(t, err, "decode node 0 site snapshot")
}

func TestSnapshotFailsWhenActionDoesNotReportOK(t *testing.T) {
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{"sites":1}}`,
		snapshot:     `{"sites":[]}`,
	}
	client := newTestClient(runner, (&recordingEnsure{}).ensure)

	_, err := readLocal(client)
	require.ErrorContains(t, err, "did not report ok")
}

func TestSnapshotPropagatesRunnerError(t *testing.T) {
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{"sites":1}}`,
		snapshotErr:  errors.New("agent unavailable"),
	}
	client := newTestClient(runner, (&recordingEnsure{}).ensure)

	_, err := readLocal(client)
	require.ErrorContains(t, err, "agent unavailable")
}

func TestSnapshotNilClientFails(t *testing.T) {
	var client *Client
	_, err := readLocal(client)
	require.ErrorContains(t, err, "node snapshot client is nil")
}

func TestLocalNodeIsNilPair(t *testing.T) {
	node, client := LocalNode()
	require.Nil(t, node)
	require.Nil(t, client)
}
