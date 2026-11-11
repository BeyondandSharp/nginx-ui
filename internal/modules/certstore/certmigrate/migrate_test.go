package certmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newControllerDB opens a throwaway controller database and registers it as the
// process-wide model database. The tests in this package do not run in parallel
// because model.Use is process-wide.
func newControllerDB(t *testing.T) *gorm.DB {
	t.Helper()
	originalSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-certmigrate-test-secret"
	t.Cleanup(func() { settings.CryptoSettings.Secret = originalSecret })

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "controller.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}))
	model.Use(db)
	t.Cleanup(func() { model.Use(nil) })
	return db
}

// createCert inserts one certificate row and returns it with its assigned id.
func createCert(t *testing.T, db *gorm.DB, cert *model.Cert) *model.Cert {
	t.Helper()
	require.NoError(t, db.Create(cert).Error)
	return cert
}

// materialCert returns a certificate with controller material. A zero issue
// node id makes the local full core the owner.
func materialCert(name string, issueNodeID uint64) *model.Cert {
	return &model.Cert{
		Name:        name,
		Filename:    name + ".conf",
		IssueNodeID: issueNodeID,
		Resource: &model.CertificateResource{
			Domain:     name + ".example.com",
			PrivateKey: []byte("-----BEGIN PRIVATE KEY-----\n" + name + "-KEY\n-----END PRIVATE KEY-----\n"),
		},
	}
}

// resourceColumn reads the raw encrypted resource column of one certificate
// row. A nil result means the column stores SQL NULL, not an empty string.
func resourceColumn(t *testing.T, db *gorm.DB, id uint64) *string {
	t.Helper()
	var rows []struct {
		Resource *string
	}
	require.NoError(t, db.Table("certs").Select("resource").Where("id = ?", id).Scan(&rows).Error)
	require.Len(t, rows, 1)
	return rows[0].Resource
}

// fakeSeeder is a Seeder with scripted outcomes. It covers removal edge cases
// the real Ensurer cannot produce, such as a node that claims the material when
// it is migrated but reports none when the controller copy is verified.
type fakeSeeder struct {
	material       bool
	hasMaterial    bool
	ensureErr      error
	hasMaterialErr error
}

func (s *fakeSeeder) EnsureCertificateOnOwningNode(context.Context, *model.Node, *agentclient.Client, *model.Cert, nodeseed.Options) error {
	return nil
}

func (s *fakeSeeder) HasMaterial(context.Context, *model.Node, *agentclient.Client, *model.Cert) (bool, error) {
	return s.hasMaterial, s.hasMaterialErr
}

func (s *fakeSeeder) EnsureCertificateMaterial(context.Context, *model.Node, *agentclient.Client, *model.Cert) (bool, error) {
	return s.material, s.ensureErr
}

// runtimeNode returns an enabled runtime node with the given id.
func runtimeNode(id uint64) *model.Node {
	return &model.Node{
		Model:   model.Model{ID: id},
		Name:    fmt.Sprintf("node-%d", id),
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
}

// fakeRecord is the node database state of one certificate.
type fakeRecord struct {
	exists      bool
	hasMaterial bool
}

// fakeRunner is a fake certificate node module. It tracks the record state per
// node key and uid so the seeder exercises the real probe and seed decisions.
type fakeRunner struct {
	records       map[string]*fakeRecord
	seedErr       error
	materialErr   error
	actions       []string
	params        []map[string]any
	nodes         []*model.Node
	clients       []*agentclient.Client
	materialSeeds []map[string]any
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{records: make(map[string]*fakeRecord)}
}

func recordKey(nodeKey, uid string) string {
	return nodeKey + "|" + uid
}

func (r *fakeRunner) Run(_ context.Context, node *model.Node, client *agentclient.Client, _ string, action string, params map[string]any) ([]byte, error) {
	r.actions = append(r.actions, action)
	r.params = append(r.params, params)
	r.nodes = append(r.nodes, node)
	r.clients = append(r.clients, client)
	nodeKey, _ := params["node_key"].(string)
	switch action {
	case nodeseed.ActionGet:
		uid, _ := params["uid"].(string)
		record := r.records[recordKey(nodeKey, uid)]
		if record == nil || !record.exists {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found"}`), nil
		}
		return []byte(`{"ok":true,"certificate":{"uid":"` + uid + `"}}`), nil
	case nodeseed.ActionSeed:
		if r.seedErr != nil {
			return nil, r.seedErr
		}
		certificates, _ := params["certificates"].([]certnode.SeedCertificate)
		for _, certificate := range certificates {
			key := recordKey(nodeKey, certificate.UID)
			record := r.records[key]
			if record == nil {
				record = &fakeRecord{}
				r.records[key] = record
			}
			record.exists = true
			if certificate.Material != nil {
				record.hasMaterial = true
				r.materialSeeds = append(r.materialSeeds, params)
			}
		}
		return []byte(`{"ok":true,"created":1}`), nil
	case nodeseed.ActionMaterialStatus:
		if r.materialErr != nil {
			return nil, r.materialErr
		}
		uid, _ := params["uid"].(string)
		record := r.records[recordKey(nodeKey, uid)]
		hasMaterial := record != nil && record.exists && record.hasMaterial
		return []byte(fmt.Sprintf(`{"ok":true,"status":{"has_material":%t}}`, hasMaterial)), nil
	default:
		return nil, errors.New("unexpected action " + action)
	}
}

// testDependencies wires a fake runner, a node fixture map and a no-op module
// activation.
func testDependencies(runner nodeseed.Runner, nodes map[uint64]*model.Node) Dependencies {
	return Dependencies{
		Runner: runner,
		LoadNode: func(id uint64) (*model.Node, error) {
			node, ok := nodes[id]
			if !ok {
				return nil, errors.New("record not found")
			}
			return node, nil
		},
		NewClient: func(*model.Node) (*agentclient.Client, error) { return nil, nil },
		EnsureModule: func(context.Context, *model.Node, *agentclient.Client, string) error {
			return nil
		},
	}
}

func TestRunMigratesLocalAndRuntimeOwners(t *testing.T) {
	db := newControllerDB(t)
	localA := createCert(t, db, materialCert("local-a", 0))
	localB := createCert(t, db, materialCert("local-b", 0))
	remote := createCert(t, db, materialCert("remote", 7))

	node := runtimeNode(7)
	runner := newFakeRunner()
	loaded := make([]uint64, 0)
	modules := make([]uint64, 0)
	deps := testDependencies(runner, map[uint64]*model.Node{7: node})
	deps.LoadNode = func(id uint64) (*model.Node, error) {
		loaded = append(loaded, id)
		return node, nil
	}
	deps.EnsureModule = func(_ context.Context, target *model.Node, _ *agentclient.Client, name string) error {
		require.Equal(t, ModuleName, name)
		if target == nil {
			modules = append(modules, 0)
		} else {
			modules = append(modules, target.ID)
		}
		return nil
	}
	migrator := NewMigrator(deps)

	result, err := migrator.Run(context.Background(), Options{})
	require.NoError(t, err)
	require.False(t, result.DryRun)
	require.Equal(t, 3, result.Checked)
	require.Equal(t, 3, result.Migrated)
	require.Zero(t, result.AlreadyPresent)
	require.Zero(t, result.Failed)
	require.Zero(t, result.Skipped)
	require.Zero(t, result.Removed)
	require.Zero(t, result.WouldRemove)
	require.Len(t, result.Items, 3)

	// Items keep controller id order.
	require.Equal(t, localA.ID, result.Items[0].CertID)
	require.Equal(t, localB.ID, result.Items[1].CertID)
	require.Equal(t, remote.ID, result.Items[2].CertID)
	require.Equal(t, "local-a.conf", result.Items[0].Filename)
	require.Equal(t, "local-b.conf", result.Items[1].Filename)
	require.Equal(t, "remote.conf", result.Items[2].Filename)
	require.EqualValues(t, 0, result.Items[0].OwningNode)
	require.EqualValues(t, 0, result.Items[1].OwningNode)
	require.EqualValues(t, 7, result.Items[2].OwningNode)
	for _, item := range result.Items {
		require.Equal(t, StatusMigrated, item.Status)
		require.False(t, item.Removed)
		require.False(t, item.WouldRemove)
		require.Empty(t, item.Error)
	}

	// Both local records use the nil/nil target and the runtime record carries
	// the node row; the module is activated once per owning node.
	require.Equal(t, []uint64{7}, loaded)
	require.Equal(t, []uint64{0, 7}, modules)
	require.Len(t, runner.actions, 15)
	for index := 0; index < 10; index++ {
		require.Nil(t, runner.nodes[index], "the local full core dispatches without a node row")
		require.Nil(t, runner.clients[index])
	}
	for index := 10; index < 15; index++ {
		require.Same(t, node, runner.nodes[index])
	}

	// The first seed of each record is metadata-only; the material seed carries
	// the controller-derived sealing key and the owner node key.
	require.Len(t, runner.materialSeeds, 3)
	byNode := map[string]int{}
	for _, params := range runner.materialSeeds {
		nodeKey, _ := params["node_key"].(string)
		byNode[nodeKey]++
		require.NotEmpty(t, params["sealer_key"])
		records := params["certificates"].([]certnode.SeedCertificate)
		require.Len(t, records, 1)
		require.NotNil(t, records[0].Material)
	}
	require.Equal(t, map[string]int{"0": 2, "7": 1}, byNode)
	// The metadata seed of a record never carries material.
	for _, index := range []int{1, 6, 11} {
		params := runner.params[index]
		require.Equal(t, nodeseed.ActionSeed, runner.actions[index])
		require.NotContains(t, params, "sealer_key")
		records := params["certificates"].([]certnode.SeedCertificate)
		require.Nil(t, records[0].Material)
	}

	// The response never carries certificate material.
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "local-a-KEY")
	require.NotContains(t, string(encoded), "remote-KEY")

	// The controller rows are only read when removal is off.
	require.NotNil(t, resourceColumn(t, db, remote.ID))
	var stored model.Cert
	require.NoError(t, db.First(&stored, remote.ID).Error)
	require.NotNil(t, stored.Resource)
	require.Equal(t, "-----BEGIN PRIVATE KEY-----\nremote-KEY\n-----END PRIVATE KEY-----\n", string(stored.Resource.PrivateKey))
	var count int64
	require.NoError(t, db.Model(&model.Cert{}).Count(&count).Error)
	require.EqualValues(t, 3, count)
}

func TestRunDryRunProbesWithoutSeedingMaterial(t *testing.T) {
	db := newControllerDB(t)
	cert := createCert(t, db, materialCert("local", 0))

	runner := newFakeRunner()
	migrator := NewMigrator(testDependencies(runner, nil))
	result, err := migrator.Run(context.Background(), Options{DryRun: true})
	require.NoError(t, err)
	require.True(t, result.DryRun)
	require.Equal(t, 1, result.Checked)
	require.Equal(t, 1, result.Migrated, "a dry run counts the records it would migrate")
	require.Zero(t, result.AlreadyPresent)
	require.Equal(t, StatusMigrated, result.Items[0].Status)

	// The record metadata is ensured so the material probe can address it, but
	// the seed carries no material and no sealing key.
	require.Equal(t, []string{nodeseed.ActionGet, nodeseed.ActionSeed, nodeseed.ActionMaterialStatus}, runner.actions)
	require.Empty(t, runner.materialSeeds)
	for _, params := range runner.params {
		require.NotContains(t, params, "sealer_key")
	}
	seedRecords := runner.params[1]["certificates"].([]certnode.SeedCertificate)
	require.Nil(t, seedRecords[0].Material)
	require.Equal(t, nodeseed.CertificateUID(cert.ID), runner.params[2]["uid"])
}

func TestRunDryRunReportsAlreadyPresentMaterial(t *testing.T) {
	db := newControllerDB(t)
	cert := createCert(t, db, materialCert("local", 0))

	runner := newFakeRunner()
	runner.records[recordKey("0", nodeseed.CertificateUID(cert.ID))] = &fakeRecord{exists: true, hasMaterial: true}
	migrator := NewMigrator(testDependencies(runner, nil))
	result, err := migrator.Run(context.Background(), Options{DryRun: true})
	require.NoError(t, err)
	require.True(t, result.DryRun)
	require.Equal(t, 1, result.Checked)
	require.Zero(t, result.Migrated)
	require.Equal(t, 1, result.AlreadyPresent)
	require.Equal(t, StatusAlreadyPresent, result.Items[0].Status)
	require.Equal(t, []string{nodeseed.ActionGet, nodeseed.ActionMaterialStatus}, runner.actions)
}

func TestRunSkipsDisabledAndMissingOwningNodes(t *testing.T) {
	db := newControllerDB(t)
	disabled := createCert(t, db, materialCert("disabled", 7))
	missing := createCert(t, db, materialCert("missing", 8))

	node := runtimeNode(7)
	node.Enabled = false
	runner := newFakeRunner()
	migrator := NewMigrator(testDependencies(runner, map[uint64]*model.Node{7: node}))
	result, err := migrator.Run(context.Background(), Options{RemoveControllerMaterial: true})
	require.NoError(t, err)
	require.Equal(t, 2, result.Checked)
	require.Zero(t, result.Migrated)
	require.Equal(t, 2, result.Skipped)
	require.Zero(t, result.Removed)
	require.Zero(t, result.WouldRemove)
	require.Equal(t, StatusSkipped, result.Items[0].Status)
	require.Equal(t, disabled.ID, result.Items[0].CertID)
	require.False(t, result.Items[0].Removed)
	require.ErrorContains(t, errors.New(result.Items[0].Error), "disabled")
	require.Equal(t, missing.ID, result.Items[1].CertID)
	require.Equal(t, StatusSkipped, result.Items[1].Status)
	require.ErrorContains(t, errors.New(result.Items[1].Error), "load owning node 8")
	require.Empty(t, runner.actions, "a skipped node is never probed or seeded")
	// A skipped certificate keeps its controller material copy.
	require.NotNil(t, resourceColumn(t, db, disabled.ID))
	require.NotNil(t, resourceColumn(t, db, missing.ID))
}

func TestRunContinuesAfterModuleActivationFailure(t *testing.T) {
	db := newControllerDB(t)
	local := createCert(t, db, materialCert("local", 0))
	remote := createCert(t, db, materialCert("remote", 7))

	node := runtimeNode(7)
	runner := newFakeRunner()
	deps := testDependencies(runner, map[uint64]*model.Node{7: node})
	deps.EnsureModule = func(_ context.Context, target *model.Node, _ *agentclient.Client, _ string) error {
		if target != nil {
			return errors.New("module \"cert-store-node\" is not enabled")
		}
		return nil
	}
	migrator := NewMigrator(deps)
	result, err := migrator.Run(context.Background(), Options{})
	require.NoError(t, err)
	require.Equal(t, 2, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Equal(t, 1, result.Failed)
	require.Equal(t, local.ID, result.Items[0].CertID)
	require.Equal(t, StatusMigrated, result.Items[0].Status)
	require.Equal(t, remote.ID, result.Items[1].CertID)
	require.Equal(t, StatusFailed, result.Items[1].Status)
	require.ErrorContains(t, errors.New(result.Items[1].Error), "cert-store-node")
	require.Len(t, runner.materialSeeds, 1, "the local record still migrates")
}

func TestRunReportsMissingControllerMaterialAndContinues(t *testing.T) {
	db := newControllerDB(t)
	missing := createCert(t, db, &model.Cert{Name: "empty", Filename: "empty.conf"})
	remote := createCert(t, db, materialCert("remote", 7))

	node := runtimeNode(7)
	runner := newFakeRunner()
	migrator := NewMigrator(testDependencies(runner, map[uint64]*model.Node{7: node}))
	result, err := migrator.Run(context.Background(), Options{})
	require.NoError(t, err)
	require.Equal(t, 2, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Equal(t, 1, result.Failed)
	require.Equal(t, missing.ID, result.Items[0].CertID)
	require.Equal(t, StatusFailed, result.Items[0].Status)
	require.ErrorContains(t, errors.New(result.Items[0].Error), "no controller material")
	require.Equal(t, remote.ID, result.Items[1].CertID)
	require.Equal(t, StatusMigrated, result.Items[1].Status)
}

func TestRunReportsMixedResultsInControllerOrder(t *testing.T) {
	db := newControllerDB(t)
	migrated := createCert(t, db, materialCert("migrated", 0))
	failed := createCert(t, db, &model.Cert{Name: "failed", Filename: "failed.conf"})
	already := createCert(t, db, materialCert("already", 0))
	skipped := createCert(t, db, materialCert("skipped", 7))

	node := runtimeNode(7)
	node.Enabled = false
	runner := newFakeRunner()
	runner.records[recordKey("0", nodeseed.CertificateUID(already.ID))] = &fakeRecord{exists: true, hasMaterial: true}
	migrator := NewMigrator(testDependencies(runner, map[uint64]*model.Node{7: node}))
	result, err := migrator.Run(context.Background(), Options{})
	require.NoError(t, err)
	require.Equal(t, 4, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Equal(t, 1, result.AlreadyPresent)
	require.Equal(t, 1, result.Failed)
	require.Equal(t, 1, result.Skipped)

	wantStatuses := []string{StatusMigrated, StatusFailed, StatusAlreadyPresent, StatusSkipped}
	wantIDs := []uint64{migrated.ID, failed.ID, already.ID, skipped.ID}
	require.Len(t, result.Items, len(wantStatuses))
	for index := range wantStatuses {
		require.Equal(t, wantIDs[index], result.Items[index].CertID)
		require.Equal(t, wantStatuses[index], result.Items[index].Status)
	}
}

func TestRunRemovesVerifiedControllerMaterial(t *testing.T) {
	db := newControllerDB(t)
	cert := createCert(t, db, materialCert("local", 0))
	var before model.Cert
	require.NoError(t, db.First(&before, cert.ID).Error)

	runner := newFakeRunner()
	migrator := NewMigrator(testDependencies(runner, nil))
	result, err := migrator.Run(context.Background(), Options{RemoveControllerMaterial: true})
	require.NoError(t, err)
	require.Equal(t, 1, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Zero(t, result.AlreadyPresent)
	require.Zero(t, result.Failed)
	require.Zero(t, result.Skipped)
	require.Equal(t, 1, result.Removed)
	require.Zero(t, result.WouldRemove)
	require.Len(t, result.Items, 1)
	item := result.Items[0]
	require.Equal(t, StatusMigrated, item.Status)
	require.True(t, item.Removed)
	require.False(t, item.WouldRemove)
	require.Empty(t, item.Error)

	// The material was migrated to the node before the controller copy was
	// cleared, and the read-only verification probe ran after the migration.
	require.Len(t, runner.materialSeeds, 1)
	require.Equal(t, []string{
		nodeseed.ActionGet,
		nodeseed.ActionSeed,
		nodeseed.ActionMaterialStatus,
		nodeseed.ActionSeed,
		nodeseed.ActionMaterialStatus,
		nodeseed.ActionMaterialStatus,
	}, runner.actions)

	// Only the encrypted material column is cleared, and it stores SQL NULL.
	require.Nil(t, resourceColumn(t, db, cert.ID))
	var stored model.Cert
	require.NoError(t, db.First(&stored, cert.ID).Error)
	require.Nil(t, stored.Resource)
	require.Equal(t, before.Name, stored.Name)
	require.Equal(t, before.Filename, stored.Filename)
	require.Equal(t, before.IssueNodeID, stored.IssueNodeID)
	require.Equal(t, before.Fingerprint, stored.Fingerprint)
	require.Equal(t, before.Domains, stored.Domains)
	require.Equal(t, before.AutoCert, stored.AutoCert)
	require.True(t, before.CreatedAt.Equal(stored.CreatedAt))
	require.True(t, before.UpdatedAt.Equal(stored.UpdatedAt), "only the resource column is written")

	// The row is kept for ARI and scheduler orchestration.
	var count int64
	require.NoError(t, db.Model(&model.Cert{}).Count(&count).Error)
	require.EqualValues(t, 1, count)

	// The report never carries certificate material.
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "local-KEY")
}

func TestRunRemovesVerifiedControllerMaterialOfRemoteOwner(t *testing.T) {
	db := newControllerDB(t)
	cert := createCert(t, db, materialCert("remote", 7))

	node := runtimeNode(7)
	runner := newFakeRunner()
	migrator := NewMigrator(testDependencies(runner, map[uint64]*model.Node{7: node}))
	result, err := migrator.Run(context.Background(), Options{RemoveControllerMaterial: true})
	require.NoError(t, err)
	require.Equal(t, 1, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Equal(t, 1, result.Removed)
	require.EqualValues(t, 7, result.Items[0].OwningNode)
	require.True(t, result.Items[0].Removed)
	require.Nil(t, resourceColumn(t, db, cert.ID))
	require.Len(t, runner.materialSeeds, 1)
}

func TestRunDryRunPredictsRemovalWithoutWriting(t *testing.T) {
	db := newControllerDB(t)
	present := createCert(t, db, materialCert("present", 0))
	copyOnly := createCert(t, db, materialCert("copy-only", 0))

	runner := newFakeRunner()
	runner.records[recordKey("0", nodeseed.CertificateUID(present.ID))] = &fakeRecord{exists: true, hasMaterial: true}
	migrator := NewMigrator(testDependencies(runner, nil))
	result, err := migrator.Run(context.Background(), Options{DryRun: true, RemoveControllerMaterial: true})
	require.NoError(t, err)
	require.True(t, result.DryRun)
	require.Equal(t, 2, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Equal(t, 1, result.AlreadyPresent)
	require.Zero(t, result.Failed)
	require.Zero(t, result.Skipped)
	require.Zero(t, result.Removed, "a dry run never clears the controller copy")
	require.Equal(t, 1, result.WouldRemove)

	// Only material the owner already reports can be predicted for removal.
	require.Equal(t, StatusAlreadyPresent, result.Items[0].Status)
	require.True(t, result.Items[0].WouldRemove)
	require.False(t, result.Items[0].Removed)
	require.Equal(t, StatusMigrated, result.Items[1].Status)
	require.False(t, result.Items[1].WouldRemove)
	require.False(t, result.Items[1].Removed)

	// Both controller copies and all node records are untouched.
	require.NotNil(t, resourceColumn(t, db, present.ID))
	require.NotNil(t, resourceColumn(t, db, copyOnly.ID))
	require.Empty(t, runner.materialSeeds)
	for _, params := range runner.params {
		require.NotContains(t, params, "sealer_key")
	}
}

func TestRunKeepsControllerMaterialWhenOwnerReportsNoMaterial(t *testing.T) {
	db := newControllerDB(t)
	cert := createCert(t, db, materialCert("local", 0))

	seeder := &fakeSeeder{material: false, hasMaterial: false}
	deps := testDependencies(newFakeRunner(), nil)
	deps.Seeder = seeder
	result, err := NewMigrator(deps).Run(context.Background(), Options{RemoveControllerMaterial: true})
	require.NoError(t, err)
	require.Equal(t, 1, result.Checked)
	require.Equal(t, 1, result.Failed)
	require.Zero(t, result.Removed)
	require.False(t, result.Items[0].Removed)
	require.Equal(t, StatusFailed, result.Items[0].Status)
	require.Contains(t, result.Items[0].Error, "does not report certificate material")
	require.Contains(t, result.Items[0].Error, "controller copy kept")
	require.NotNil(t, resourceColumn(t, db, cert.ID))
}

func TestRunKeepsControllerMaterialWhenVerificationFails(t *testing.T) {
	db := newControllerDB(t)
	cert := createCert(t, db, materialCert("local", 0))

	seeder := &fakeSeeder{material: false, hasMaterial: true, hasMaterialErr: errors.New("agent request failed")}
	deps := testDependencies(newFakeRunner(), nil)
	deps.Seeder = seeder
	result, err := NewMigrator(deps).Run(context.Background(), Options{RemoveControllerMaterial: true})
	require.NoError(t, err)
	require.Equal(t, 1, result.Checked)
	require.Equal(t, 1, result.Failed)
	require.Zero(t, result.Removed)
	require.False(t, result.Items[0].Removed)
	require.Contains(t, result.Items[0].Error, "verify certificate material")
	require.NotContains(t, result.Items[0].Error, "local-KEY")
	require.NotNil(t, resourceColumn(t, db, cert.ID))
}

func TestRunReportsMixedRemovalResults(t *testing.T) {
	db := newControllerDB(t)
	migrated := createCert(t, db, materialCert("migrated", 0))
	already := createCert(t, db, materialCert("already", 7))
	failed := createCert(t, db, materialCert("failed", 9))
	skipped := createCert(t, db, materialCert("skipped", 8))

	runner := newFakeRunner()
	runner.records[recordKey("7", nodeseed.CertificateUID(already.ID))] = &fakeRecord{exists: true, hasMaterial: true}
	deps := testDependencies(runner, map[uint64]*model.Node{7: runtimeNode(7), 9: runtimeNode(9)})
	deps.EnsureModule = func(_ context.Context, target *model.Node, _ *agentclient.Client, _ string) error {
		if target != nil && target.ID == 9 {
			return errors.New("module \"cert-store-node\" is not enabled")
		}
		return nil
	}
	migrator := NewMigrator(deps)
	result, err := migrator.Run(context.Background(), Options{RemoveControllerMaterial: true})
	require.NoError(t, err)
	require.Equal(t, 4, result.Checked)
	require.Equal(t, 1, result.Migrated)
	require.Equal(t, 1, result.AlreadyPresent)
	require.Equal(t, 1, result.Failed)
	require.Equal(t, 1, result.Skipped)
	require.Equal(t, 2, result.Removed)
	require.Zero(t, result.WouldRemove)

	wantStatuses := []string{StatusMigrated, StatusAlreadyPresent, StatusFailed, StatusSkipped}
	wantIDs := []uint64{migrated.ID, already.ID, failed.ID, skipped.ID}
	wantRemoved := []bool{true, true, false, false}
	require.Len(t, result.Items, len(wantStatuses))
	for index := range wantStatuses {
		require.Equal(t, wantIDs[index], result.Items[index].CertID)
		require.Equal(t, wantStatuses[index], result.Items[index].Status)
		require.Equal(t, wantRemoved[index], result.Items[index].Removed)
	}

	require.Nil(t, resourceColumn(t, db, migrated.ID))
	require.Nil(t, resourceColumn(t, db, already.ID))
	require.NotNil(t, resourceColumn(t, db, failed.ID), "a failed migration keeps the controller copy")
	require.NotNil(t, resourceColumn(t, db, skipped.ID), "a skipped owner keeps the controller copy")
	require.Contains(t, result.Items[2].Error, "cert-store-node")
}

func TestRunRequiresControllerDatabase(t *testing.T) {
	previous := model.UseDB()
	model.Use(nil)
	t.Cleanup(func() { model.Use(previous) })

	migrator := NewMigrator(Dependencies{})
	_, err := migrator.Run(context.Background(), Options{})
	require.ErrorContains(t, err, "controller database is unavailable")
}
