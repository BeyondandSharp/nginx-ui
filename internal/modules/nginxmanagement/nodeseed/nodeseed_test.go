package nodeseed

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newControllerDB opens a throwaway controller database, registers it as the
// process-wide model database and returns it. The tests in this package do not
// run in parallel because model.Use is process-wide.
func newControllerDB(t *testing.T) *gorm.DB {
	t.Helper()
	originalSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "nodeseed-test-secret"
	t.Cleanup(func() { settings.CryptoSettings.Secret = originalSecret })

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

func runtimeNode(id uint64) *model.Node {
	return &model.Node{
		Model: model.Model{ID: id},
		Name:  "node",
		Kind:  model.NodeKindRuntime,
	}
}

// recordingRunner is a fake module runner for the seeder.
type recordingRunner struct {
	statusResult string
	seedErr      error
	actions      []string
	params       []map[string]any
}

func (r *recordingRunner) Run(_ context.Context, _ *model.Node, _ *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	r.params = append(r.params, params)
	switch action {
	case ActionStatus:
		return []byte(r.statusResult), nil
	case ActionSeed:
		if r.seedErr != nil {
			return nil, r.seedErr
		}
		return []byte(`{"ok":true}`), nil
	default:
		return nil, errors.New("unexpected action " + action)
	}
}

func TestBuildFiltersRecordsForNode(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()

	nsTarget := &model.Namespace{Name: "target", SyncNodeIds: []uint64{7}}
	nsOther := &model.Namespace{Name: "other", SyncNodeIds: []uint64{9}}
	nsLocal := &model.Namespace{Name: "local"}
	require.NoError(t, db.Create(nsTarget).Error)
	require.NoError(t, db.Create(nsOther).Error)
	require.NoError(t, db.Create(nsLocal).Error)

	sites := []*model.Site{
		{Path: "sites-available/direct", SyncNodeIDs: []uint64{7}},
		{Path: "sites-available/by-namespace", NamespaceID: nsTarget.ID},
		{Path: "sites-available/other", SyncNodeIDs: []uint64{9}},
		{Path: "sites-available/local"},
		{Path: "sites-available/ingress", SyncNodeIDs: []uint64{7}, ManagedBy: "ingress:demo"},
	}
	for _, site := range sites {
		require.NoError(t, db.Create(site).Error)
	}
	streams := []*model.Stream{
		{Path: "streams-available/direct", SyncNodeIDs: []uint64{7}},
		{Path: "streams-available/by-namespace", NamespaceID: nsTarget.ID},
		{Path: "streams-available/other", SyncNodeIDs: []uint64{9}},
	}
	for _, stream := range streams {
		require.NoError(t, db.Create(stream).Error)
	}
	require.NoError(t, db.Create(&model.AccessList{Name: "allow", Slug: "allow"}).Error)
	require.NoError(t, db.Create(&model.AccessList{Name: "deny", Slug: "deny"}).Error)
	require.NoError(t, db.Create(&model.UpstreamConfig{Socket: "127.0.0.1:8080"}).Error)

	certSynced := &model.Cert{
		Name: "synced", Filename: "synced.pem", SyncNodeIds: []uint64{7},
		Resource: &model.CertificateResource{PrivateKey: []byte("super-secret-key")},
	}
	certIssued := &model.Cert{Name: "issued-on-node", Filename: "issued.pem", IssueNodeID: 7}
	certOther := &model.Cert{Name: "other", Filename: "other.pem", SyncNodeIds: []uint64{9}}
	for _, cert := range []*model.Cert{certSynced, certIssued, certOther} {
		require.NoError(t, db.Create(cert).Error)
	}

	seed, err := Build(ctx, 7)
	require.NoError(t, err)
	counts := seed.Counts()
	require.Equal(t, 3, counts["namespaces"], "every namespace is a read-only snapshot")
	require.Equal(t, 3, counts["sites"], "direct, namespace-targeted and ingress sites target the node")
	require.Equal(t, 2, counts["streams"])
	require.Equal(t, 2, counts["access_lists"])
	require.Equal(t, 1, counts["upstream_configs"])
	require.Equal(t, 2, counts["certificates"])

	paths := make([]string, 0, len(seed.Sites))
	for _, site := range seed.Sites {
		paths = append(paths, site.Path)
	}
	require.ElementsMatch(t, []string{
		"sites-available/direct", "sites-available/by-namespace", "sites-available/ingress",
	}, paths, "ingress-generated sites are delivered records and stay included")

	filenames := make([]string, 0, len(seed.Certificates))
	for _, cert := range seed.Certificates {
		filenames = append(filenames, cert.Filename)
	}
	require.ElementsMatch(t, []string{"synced.pem", "issued.pem"}, filenames)

	// The payload must never carry certificate material, even though the
	// controller row has it.
	raw, err := json.Marshal(seed.Params(NodeKey(7)))
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private_key")
	require.NotContains(t, string(raw), "super-secret-key")
	require.NotContains(t, string(raw), "BEGIN PRIVATE KEY")
}

func TestBuildReturnsEmptyArraysWhenNothingTargetsTheNode(t *testing.T) {
	newControllerDB(t)
	seed, err := Build(context.Background(), 42)
	require.NoError(t, err)
	raw, err := json.Marshal(seed.Params("42"))
	require.NoError(t, err)
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &payload))
	for _, key := range []string{"namespaces", "sites", "streams", "access_lists", "upstream_configs", "certificates"} {
		require.Equal(t, "[]", string(payload[key]), "%s must be an empty array", key)
	}
}

func TestEnsureNodeSeededSeedsEmptyNodeOnce(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Site{Path: "sites-available/one", SyncNodeIDs: []uint64{7}}).Error)

	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"sites":0}}`}
	ensurer := NewEnsurer(runner)
	node := runtimeNode(7)

	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)
	require.Equal(t, "7", runner.params[1]["node_key"])
	sites, ok := runner.params[1]["sites"].([]*model.Site)
	require.True(t, ok)
	require.Len(t, sites, 1, "the controller site must travel in the seed payload")

	// The second request in the same process reuses the marker and asks the
	// module for nothing.
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)
}

func TestEnsureNodeSeededSkipsPopulatedNode(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"sites":2,"streams":1}}`}
	ensurer := NewEnsurer(runner)
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), runtimeNode(7), nil))
	require.Equal(t, []string{ActionStatus}, runner.actions, "a non-empty node database must not be seeded again")
}

func TestEnsureNodeSeededRetriesAfterFailure(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{
		statusResult: `{"ok":true,"counts":{}}`,
		seedErr:      errors.New("agent unavailable"),
	}
	ensurer := NewEnsurer(runner)
	node := runtimeNode(7)

	require.ErrorContains(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil), "agent unavailable")
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)

	// A failed seed is not remembered, so the next request retries.
	runner.seedErr = nil
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Equal(t, []string{ActionStatus, ActionSeed, ActionStatus, ActionSeed}, runner.actions)
}

func TestEnsureNodeSeededIgnoresNonRuntimeNode(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{}}`}
	ensurer := NewEnsurer(runner)
	node := runtimeNode(7)
	node.Kind = model.NodeKindFull
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), node, nil))
	require.Empty(t, runner.actions)
	require.NoError(t, ensurer.EnsureNodeSeeded(context.Background(), nil, nil))
	require.Empty(t, runner.actions)
}

func TestNodeHasRecordsAcceptsStatusShapes(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "nested counts empty", raw: `{"counts":{}}`, want: false},
		{name: "nested counts populated", raw: `{"counts":{"sites":1}}`, want: true},
		{name: "flat counts", raw: `{"sites":0,"streams":3}`, want: true},
		{name: "flat empty", raw: `{"sites":0,"streams":0}`, want: false},
		{name: "unrelated numbers ignored", raw: `{"format_version":3,"schema":2}`, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := nodeHasRecords([]byte(test.raw))
			require.NoError(t, err)
			require.Equal(t, test.want, got)
		})
	}

	// A module failure is reported, not treated as an empty database.
	_, err := nodeHasRecords([]byte(`{"ok":false,"error":"db unavailable"}`))
	require.ErrorContains(t, err, "db unavailable")
}

func TestModuleActionError(t *testing.T) {
	require.NoError(t, ModuleActionError([]byte(`{"ok":true,"status":200}`)))
	require.Error(t, ModuleActionError([]byte(`{"ok":false}`)))
	require.NoError(t, ModuleActionError([]byte(`not json`)))
	err := ModuleActionError([]byte(`{"ok":false,"message":"boom"}`))
	require.ErrorContains(t, err, "boom")
}

func TestBuildLocalIncludesEveryRecord(t *testing.T) {
	db := newControllerDB(t)
	ctx := context.Background()

	ns := &model.Namespace{Name: "local"}
	require.NoError(t, db.Create(ns).Error)
	require.NoError(t, db.Create(&model.Site{Path: "sites-available/local", NamespaceID: ns.ID}).Error)
	require.NoError(t, db.Create(&model.Site{Path: "sites-available/node", SyncNodeIDs: []uint64{7}}).Error)
	require.NoError(t, db.Create(&model.Stream{Path: "streams-available/local"}).Error)
	require.NoError(t, db.Create(&model.AccessList{Name: "acl", Slug: "acl"}).Error)
	require.NoError(t, db.Create(&model.UpstreamConfig{Socket: "127.0.0.1:8080"}).Error)
	require.NoError(t, db.Create(&model.Cert{Name: "cert", Filename: "cert.conf", SyncNodeIds: []uint64{9}}).Error)

	seed, err := BuildLocal(ctx)
	require.NoError(t, err)
	require.Len(t, seed.Sites, 2, "the local node owns every site")
	require.Len(t, seed.Streams, 1)
	require.Len(t, seed.AccessLists, 1)
	require.Len(t, seed.UpstreamConfigs, 1)
	require.Len(t, seed.Certificates, 1, "certificate metadata is included regardless of sync targets")
	require.Len(t, seed.Namespaces, 1)
	require.Equal(t, "0", NodeKey(0))
}

func TestEnsureLocalSeededSeedsNodeKeyZeroOnce(t *testing.T) {
	db := newControllerDB(t)
	require.NoError(t, db.Create(&model.Site{Path: "sites-available/local"}).Error)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"sites":0}}`}
	ensurer := NewEnsurer(runner)

	require.NoError(t, ensurer.EnsureLocalSeeded(context.Background()))
	require.Equal(t, []string{ActionStatus, ActionSeed}, runner.actions)
	require.Equal(t, LocalNodeKey, runner.params[1]["node_key"])

	// The in-process marker keeps a busy API from asking db.status again.
	require.NoError(t, ensurer.EnsureLocalSeeded(context.Background()))
	require.Len(t, runner.actions, 2)
}

func TestEnsureLocalSeededSkipsPopulatedDatabase(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"sites":2}}`}
	ensurer := NewEnsurer(runner)

	require.NoError(t, ensurer.EnsureLocalSeeded(context.Background()))
	require.Equal(t, []string{ActionStatus}, runner.actions, "a populated local database is not reseeded")
}

func TestEnsureLocalSeededRetriesAfterFailure(t *testing.T) {
	newControllerDB(t)
	runner := &recordingRunner{statusResult: `{"ok":true,"counts":{"sites":0}}`, seedErr: errors.New("seed rejected")}
	ensurer := NewEnsurer(runner)

	require.Error(t, ensurer.EnsureLocalSeeded(context.Background()))
	runner.seedErr = nil
	require.NoError(t, ensurer.EnsureLocalSeeded(context.Background()))
	require.Equal(t, []string{ActionStatus, ActionSeed, ActionStatus, ActionSeed}, runner.actions)
}
