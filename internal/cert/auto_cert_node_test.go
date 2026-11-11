package cert

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/noderenewal"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// nodeOnlySeams replaces the node-only renewal dependencies of one test. Every
// seam answers locally, so a test never needs a live node, module or ACME
// server.
type nodeOnlySeams struct {
	coverage     autoCertNodeCoverage
	coverageErr  error
	nodes        []*model.Node
	nodesErr     error
	newClientErr map[uint64]error
	ensureErr    map[uint64]error
	records      map[uint64][]nodeapi.Certificate
	listErr      error
	entries      map[uint64][]noderenewal.PlanEntry
	planErr      error
	renewErr     map[string]error
	renewResults map[string]noderenewal.Result

	ensured   []uint64
	listed    []uint64
	planned   []uint64
	renewed   []nodeapi.Certificate
	renewOpts []noderenewal.Options
	renewNode []*model.Node
}

// install replaces the package seams for one test and restores them after it.
func (s *nodeOnlySeams) install(t *testing.T) {
	t.Helper()
	original := autoCertNodeOnlyDependencies
	t.Cleanup(func() { autoCertNodeOnlyDependencies = original })

	deps := original
	coverage := s.coverage
	if coverage == nil {
		coverage = autoCertNodeCoverage{}
	}
	deps.loadCoverage = func() (autoCertNodeCoverage, error) {
		if s.coverageErr != nil {
			return nil, s.coverageErr
		}
		return coverage, nil
	}
	if s.nodesErr != nil {
		deps.loadNodes = func() ([]*model.Node, error) { return nil, s.nodesErr }
	} else if s.nodes != nil {
		nodes := s.nodes
		deps.loadNodes = func() ([]*model.Node, error) { return nodes, nil }
	}
	deps.newClient = func(node *model.Node) (*agentclient.Client, error) {
		if err := s.newClientErr[node.ID]; err != nil {
			return nil, err
		}
		return nil, nil
	}
	deps.ensureModule = func(_ context.Context, node *model.Node, _ *agentclient.Client, _ string) error {
		nodeID, _ := nodeOnlyTarget(node)
		s.ensured = append(s.ensured, nodeID)
		return s.ensureErr[nodeID]
	}
	deps.listAutoCert = func(_ context.Context, node *model.Node, _ *agentclient.Client) ([]nodeapi.Certificate, error) {
		nodeID, _ := nodeOnlyTarget(node)
		s.listed = append(s.listed, nodeID)
		if s.listErr != nil {
			return nil, s.listErr
		}
		return s.records[nodeID], nil
	}
	deps.plan = func(_ context.Context, node *model.Node, _ *agentclient.Client, _ int, _ time.Time) ([]noderenewal.PlanEntry, error) {
		nodeID, _ := nodeOnlyTarget(node)
		s.planned = append(s.planned, nodeID)
		return s.entries[nodeID], s.planErr
	}
	deps.renewRecord = func(_ context.Context, node *model.Node, _ *agentclient.Client, record nodeapi.Certificate, options noderenewal.Options) (noderenewal.Result, error) {
		s.renewed = append(s.renewed, record)
		s.renewOpts = append(s.renewOpts, options)
		s.renewNode = append(s.renewNode, node)
		if err := s.renewErr[record.UID]; err != nil {
			return noderenewal.Result{}, err
		}
		if result, ok := s.renewResults[record.UID]; ok {
			return result, nil
		}
		return noderenewal.Result{UID: record.UID, LegacyID: record.LegacyID, Renewed: true}, nil
	}
	autoCertNodeOnlyDependencies = deps
}

// nodeOnlyTestRecord returns a node-owned auto-cert record.
func nodeOnlyTestRecord(uid string, legacyID uint64, filename string) nodeapi.Certificate {
	return nodeapi.Certificate{
		UID:                   uid,
		LegacyID:              legacyID,
		Name:                  filename,
		Filename:              filename,
		Domains:               []string{"node-only.example.com"},
		SSLCertificatePath:    "/etc/nginx/ssl/node-only/fullchain.cer",
		SSLCertificateKeyPath: "/etc/nginx/ssl/node-only/key.pem",
		AutoCert:              model.AutoCertEnabled,
		ChallengeMethod:       model.CertChallengeMethodHTTP01,
		KeyType:               "EC256",
	}
}

func TestAutoCertNodeOnlyRenewsDueNodeOnlyRecord(t *testing.T) {
	db := newAutoCertTestDB(t)
	controller := &model.Cert{
		Name:            "seeded",
		Filename:        "seeded.conf",
		Domains:         []string{"seeded.example.com"},
		AutoCert:        model.AutoCertEnabled,
		ChallengeMethod: model.CertChallengeMethodHTTP01,
		Status:          model.CertStatusSuccess,
	}
	require.NoError(t, db.Create(controller).Error)

	seams := &nodeOnlySeams{
		coverage: autoCertNodeCoverage{0: {controller.ID: {}}},
		nodes:    []*model.Node{},
		records: map[uint64][]nodeapi.Certificate{0: {
			nodeOnlyTestRecord("uid-covered", controller.ID, "seeded.conf"),
			nodeOnlyTestRecord("uid-node-only", 2, "node-only.conf"),
			nodeOnlyTestRecord("uid-idle", 3, "idle.conf"),
		}},
		entries: map[uint64][]noderenewal.PlanEntry{0: {
			{UID: "uid-covered", Filename: "seeded.conf", Due: true},
			{UID: "uid-node-only", Filename: "node-only.conf", Due: true},
			{UID: "uid-idle", Filename: "idle.conf", Due: false},
		}},
	}
	seams.install(t)

	autoCertNodeOnly()

	require.Equal(t, []uint64{0}, seams.ensured)
	require.Equal(t, []uint64{0}, seams.listed)
	require.Equal(t, []uint64{0}, seams.planned)

	// The controller-covered record and the not-due record never reach the
	// node module; only the node-only due record is renewed.
	require.Len(t, seams.renewed, 1)
	require.Equal(t, "uid-node-only", seams.renewed[0].UID)
	require.True(t, seams.renewOpts[0].Force)
	require.Equal(t, 30, seams.renewOpts[0].RenewBeforeDays)
	require.Nil(t, seams.renewNode[0], "the local full core dispatches without a node row")

	// The pass only reads the controller row: no auto-renew bookkeeping ran.
	var stored model.Cert
	require.NoError(t, db.First(&stored, controller.ID).Error)
	require.Equal(t, model.CertStatusSuccess, stored.Status)
	require.Nil(t, stored.LastAutoRenewAt)
	require.Nil(t, stored.LastAttemptAt)
	require.Empty(t, stored.LastError)

	notifications := loadNotifications(t, db)
	require.Len(t, notifications, 1)
	require.Equal(t, "Renew Certificate Success", notifications[0].Title)
	require.Equal(t, model.NotificationSuccess, notifications[0].Type)
	details, ok := notifications[0].Details.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "0", details["node_key"])
	require.Equal(t, "node-only.conf", details["filename"])
	name, ok := details["name"].(string)
	require.True(t, ok)
	require.Contains(t, name, "node-only.conf")
	require.Contains(t, name, "on node 0")
}

func TestAutoCertNodeOnlyContinuesAfterRecordFailure(t *testing.T) {
	db := newAutoCertTestDB(t)
	seams := &nodeOnlySeams{
		coverage: autoCertNodeCoverage{},
		nodes:    []*model.Node{},
		records: map[uint64][]nodeapi.Certificate{0: {
			nodeOnlyTestRecord("uid-fails", 2, "fails.conf"),
			nodeOnlyTestRecord("uid-works", 3, "works.conf"),
		}},
		entries: map[uint64][]noderenewal.PlanEntry{0: {
			{UID: "uid-fails", Due: true},
			{UID: "uid-works", Due: true},
		}},
		renewErr: map[string]error{"uid-fails": errors.New("no certificate material on the node")},
	}
	seams.install(t)

	autoCertNodeOnly()

	require.Len(t, seams.renewed, 2, "one failed record must not abort the pass")
	notifications := loadNotifications(t, db)
	require.Len(t, notifications, 2)

	failure := notifications[0]
	require.Equal(t, "Renew Certificate Error", failure.Title)
	require.Equal(t, model.NotificationError, failure.Type)
	details := failure.Details.(map[string]any)
	require.Contains(t, details["error"], "no certificate material")
	require.Equal(t, "0", details["node_key"])
	require.Equal(t, "fails.conf", details["filename"])

	success := notifications[1]
	require.Equal(t, "Renew Certificate Success", success.Title)
	require.Equal(t, model.NotificationSuccess, success.Type)
}

func TestAutoCertNodeOnlySkipsNodeWithoutModule(t *testing.T) {
	db := newAutoCertTestDB(t)
	seams := &nodeOnlySeams{
		coverage:  autoCertNodeCoverage{},
		nodes:     []*model.Node{},
		records:   map[uint64][]nodeapi.Certificate{0: {nodeOnlyTestRecord("uid-a", 2, "a.conf")}},
		entries:   map[uint64][]noderenewal.PlanEntry{0: {{UID: "uid-a", Due: true}}},
		ensureErr: map[uint64]error{0: errors.New(`module "cert-store-node" is absent`)},
	}
	seams.install(t)

	autoCertNodeOnly()

	require.Equal(t, []uint64{0}, seams.ensured)
	require.Empty(t, seams.listed)
	require.Empty(t, seams.planned)
	require.Empty(t, seams.renewed, "an unavailable module must not produce a renewal attempt")
	require.Empty(t, loadNotifications(t, db))
}

func TestAutoCertNodeOnlySkipsListFailure(t *testing.T) {
	db := newAutoCertTestDB(t)
	seams := &nodeOnlySeams{
		coverage: autoCertNodeCoverage{},
		nodes:    []*model.Node{},
		listErr:  errors.New("certificate list failed"),
	}
	seams.install(t)

	autoCertNodeOnly()

	require.Equal(t, []uint64{0}, seams.listed)
	require.Empty(t, seams.planned)
	require.Empty(t, seams.renewed)
	require.Empty(t, loadNotifications(t, db))
}

func TestAutoCertNodeOnlyScansEnabledRuntimeNodes(t *testing.T) {
	db := newAutoCertTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Node{}))
	require.NoError(t, db.Create(&model.Node{
		Model: model.Model{ID: 7}, Name: "disabled", Kind: model.NodeKindRuntime, Enabled: false,
	}).Error)
	require.NoError(t, db.Create(&model.Node{
		Model: model.Model{ID: 8}, Name: "enabled", Kind: model.NodeKindRuntime, Enabled: true,
	}).Error)

	seams := &nodeOnlySeams{
		coverage: autoCertNodeCoverage{},
		records: map[uint64][]nodeapi.Certificate{8: {
			nodeOnlyTestRecord("uid-node-8", 11, "node-8.conf"),
		}},
		entries: map[uint64][]noderenewal.PlanEntry{8: {{UID: "uid-node-8", Due: true}}},
	}
	seams.install(t)

	autoCertNodeOnly()

	require.Equal(t, []uint64{0, 8}, seams.ensured)
	require.Equal(t, []uint64{0, 8}, seams.listed)
	require.Equal(t, []uint64{8}, seams.planned)
	require.Len(t, seams.renewed, 1)
	require.Equal(t, "uid-node-8", seams.renewed[0].UID)
	require.NotNil(t, seams.renewNode[0])
	require.EqualValues(t, 8, seams.renewNode[0].ID)

	notifications := loadNotifications(t, db)
	require.Len(t, notifications, 1)
	details := notifications[0].Details.(map[string]any)
	require.Equal(t, "8", details["node_key"])
	require.Equal(t, "node-8.conf", details["filename"])
}

func TestAutoCertNodeOnlySkipsOfflineNode(t *testing.T) {
	newAutoCertTestDB(t)
	disabled := &model.Node{Model: model.Model{ID: 7}, Name: "offline", Kind: model.NodeKindRuntime, Enabled: true}
	online := &model.Node{Model: model.Model{ID: 8}, Name: "online", Kind: model.NodeKindRuntime, Enabled: true}
	seams := &nodeOnlySeams{
		coverage:     autoCertNodeCoverage{},
		nodes:        []*model.Node{disabled, online},
		newClientErr: map[uint64]error{7: errors.New("agent is unreachable")},
		records: map[uint64][]nodeapi.Certificate{8: {
			nodeOnlyTestRecord("uid-online", 11, "online.conf"),
		}},
		entries: map[uint64][]noderenewal.PlanEntry{8: {{UID: "uid-online", Due: true}}},
	}
	seams.install(t)

	autoCertNodeOnly()

	require.Equal(t, []uint64{0, 8}, seams.ensured, "an offline node is skipped before its module is used")
	require.Equal(t, []uint64{0, 8}, seams.listed)
	require.Len(t, seams.renewed, 1)
	require.Equal(t, "uid-online", seams.renewed[0].UID)
}

func TestAutoCertNodeOnlySkipsControllerCoveredRecords(t *testing.T) {
	coverage := autoCertNodeCoverage{
		0: {1: {}},
		7: {2: {}},
	}
	require.True(t, coverage.covers(0, 1))
	require.True(t, coverage.covers(7, 2))
	require.False(t, coverage.covers(0, 2))
	require.False(t, coverage.covers(7, 1))
	require.False(t, coverage.covers(0, 0), "a record without a legacy id cannot be covered")
	require.False(t, autoCertNodeCoverage(nil).covers(0, 1))
}

func TestLoadAutoCertNodeCoverage(t *testing.T) {
	db := newAutoCertTestDB(t)
	local := &model.Cert{Name: "local", Filename: "local.conf", AutoCert: model.AutoCertEnabled}
	remote := &model.Cert{Name: "remote", Filename: "remote.conf", AutoCert: model.AutoCertEnabled, IssueNodeID: 7}
	require.NoError(t, db.Create(local).Error)
	require.NoError(t, db.Create(remote).Error)
	// A pre-migration controller row may still carry a NULL issue node.
	require.NoError(t, db.Exec("INSERT INTO certs (name, issue_node_id) VALUES (?, NULL)", "legacy").Error)
	var legacyID uint64
	require.NoError(t, db.Raw("SELECT id FROM certs WHERE name = ?", "legacy").Scan(&legacyID).Error)
	require.NotZero(t, legacyID)

	coverage, err := loadAutoCertNodeCoverage()
	require.NoError(t, err)
	require.True(t, coverage.covers(0, local.ID))
	require.True(t, coverage.covers(7, remote.ID))
	require.True(t, coverage.covers(0, legacyID), "a NULL issue node belongs to the local full core")
	require.False(t, coverage.covers(7, local.ID))
}

func TestLoadAutoCertNodeCoverageRequiresControllerDatabase(t *testing.T) {
	original := model.UseDB()
	model.Use(nil)
	t.Cleanup(func() { model.Use(original) })

	_, err := loadAutoCertNodeCoverage()
	require.ErrorContains(t, err, "unavailable")
	_, err = loadEnabledRuntimeNodes()
	require.ErrorContains(t, err, "unavailable")
}

func TestAutoCertRunsNodeOnlyPass(t *testing.T) {
	newAutoCertTestDB(t)
	original := autoCertNodeOnlyPass
	t.Cleanup(func() { autoCertNodeOnlyPass = original })
	called := false
	autoCertNodeOnlyPass = func() { called = true }

	AutoCert()
	require.True(t, called, "the cron must run the node-only pass after the controller loop")
}

func TestNodeOnlyCertificateNameCarriesNodeAndFilename(t *testing.T) {
	name := nodeOnlyCertificateName(nodeOnlyTestRecord("uid-a", 2, "a.conf"), "7")
	require.Contains(t, name, "node-only.example.com")
	require.Contains(t, name, "a.conf")
	require.Contains(t, name, "on node 7")

	// A record without domains still names the file and the node.
	record := nodeOnlyTestRecord("uid-b", 3, "b.conf")
	record.Domains = nil
	name = nodeOnlyCertificateName(record, "0")
	require.Equal(t, "b.conf on node 0", name)
}

// loadNotifications returns every persisted notification in creation order.
func loadNotifications(t *testing.T, db *gorm.DB) []model.Notification {
	t.Helper()
	var notifications []model.Notification
	require.NoError(t, db.Order("id").Find(&notifications).Error)
	return notifications
}
