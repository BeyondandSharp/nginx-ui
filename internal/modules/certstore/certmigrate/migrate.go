package certmigrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
)

const (
	// ModuleName is the node module that owns the certificate records.
	ModuleName = nodeseed.ModuleName
	// ActionMaterialMigrate is the module action name an audit entry records for
	// one bulk material migration run.
	ActionMaterialMigrate = "certs.material.migrate"
)

// Per-certificate status values of a migration run.
const (
	// StatusMigrated means the owner record now carries the certificate
	// material. In a dry run it means the record would be migrated.
	StatusMigrated = "migrated"
	// StatusAlreadyPresent means the owner record already carried the material
	// before this run.
	StatusAlreadyPresent = "already_present"
	// StatusFailed means the certificate could not be processed. The migration
	// continues with the remaining certificates.
	StatusFailed = "failed"
	// StatusSkipped means the owner could not be addressed, for example a
	// missing or disabled node, so the certificate was not probed or migrated.
	StatusSkipped = "skipped"
)

// Options tune one migration run.
type Options struct {
	// DryRun probes every owner record without writing certificate material.
	// The record metadata is still ensured so the probe addresses an existing
	// node record.
	DryRun bool
	// RemoveControllerMaterial clears the controller copy of the certificate
	// material after the owning node reported the verified material. It is off
	// by default, so a plain run only copies. The controller row itself is kept
	// for ARI and scheduler orchestration, and the certificate files on the
	// controller host are never removed.
	//
	// With DryRun the removal is a prediction: an owner record that already
	// reports material is counted as WouldRemove and nothing is written. A dry
	// run does not copy material itself, so material that is not on the owner
	// yet cannot be predicted for removal.
	RemoveControllerMaterial bool
}

// Item is the outcome of one controller certificate. It never carries
// certificate material: only the record identity and the node that owns it.
type Item struct {
	// CertID is the transitional controller certificate id.
	CertID uint64 `json:"cert_id"`
	// Filename is the nginx configuration filename of the record.
	Filename string `json:"filename"`
	// OwningNode is the controller node id that owns the material; zero is the
	// local full core.
	OwningNode uint64 `json:"owning_node"`
	// Status is one of the status values of this package.
	Status string `json:"status"`
	// Removed reports whether this run cleared the controller certificate
	// material copy. It is false in a dry run.
	Removed bool `json:"removed"`
	// WouldRemove reports a dry run prediction: the owner already reports
	// material, so a real run with RemoveControllerMaterial would clear the
	// controller copy. It is always false in a real run.
	WouldRemove bool `json:"would_remove"`
	// Error explains a failed or skipped certificate. It never contains
	// certificate material.
	Error string `json:"error,omitempty"`
}

// Result summarizes one migration run. Items keep controller id order, so an
// operator can correlate the report with the certificate list.
type Result struct {
	// DryRun reports whether the run only probed the owner records.
	DryRun bool `json:"dry_run"`
	// Checked is the number of controller certificates the run examined.
	Checked int `json:"checked"`
	// Migrated counts the records that now carry material, or would in a dry
	// run.
	Migrated int `json:"migrated"`
	// AlreadyPresent counts the records that already carried material.
	AlreadyPresent int `json:"already_present"`
	// Failed counts the records that could not be processed.
	Failed int `json:"failed"`
	// Skipped counts the records whose owning node could not be addressed.
	Skipped int `json:"skipped"`
	// Removed counts the controller material copies this run cleared.
	Removed int `json:"removed"`
	// WouldRemove counts the controller material copies a dry run predicts a
	// real RemoveControllerMaterial run would clear.
	WouldRemove int `json:"would_remove"`
	// Items is the per-certificate outcome in controller id order.
	Items []Item `json:"items"`
}

// Seeder ensures the owner record of a certificate and probes or migrates its
// material. *nodeseed.Ensurer is the production implementation; the interface
// lets a caller test the migration without an agent.
type Seeder interface {
	EnsureCertificateOnOwningNode(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert, options nodeseed.Options) error
	HasMaterial(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert) (bool, error)
	EnsureCertificateMaterial(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert) (bool, error)
}

// Dependencies are the seams of a Migrator. The zero value uses the production
// implementation.
type Dependencies struct {
	// Runner executes the node module actions. nodemodule.Run is the default.
	Runner nodeseed.Runner
	// LoadNode loads a controller node row by id.
	LoadNode func(id uint64) (*model.Node, error)
	// NewClient creates the agent client of a runtime node.
	NewClient func(node *model.Node) (*agentclient.Client, error)
	// EnsureModule activates the certificate node module on the owning node
	// before the record is probed, so the local full core installs the bundled
	// module and a runtime node receives it through the agent.
	EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error
	// Seeder ensures the record and migrates its material. The default derives
	// an Ensurer from Runner.
	Seeder Seeder
}

// Migrator walks the controller certificate records and copies the material of
// each record to the node that owns it. With RemoveControllerMaterial it also
// clears the controller material copy of every record whose owner reports the
// verified material.
type Migrator struct {
	seeder       Seeder
	loadNode     func(id uint64) (*model.Node, error)
	newClient    func(node *model.Node) (*agentclient.Client, error)
	ensureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error
}

// NewMigrator returns a migrator for the given dependencies.
func NewMigrator(deps Dependencies) *Migrator {
	runner := deps.Runner
	if runner == nil {
		runner = nodeseed.RunnerFunc(nodemodule.Run)
	}
	seeder := deps.Seeder
	if seeder == nil {
		seeder = nodeseed.NewEnsurer(runner)
	}
	loadNode := deps.LoadNode
	if loadNode == nil {
		loadNode = func(id uint64) (*model.Node, error) {
			n := query.Node
			return n.Where(n.ID.Eq(id)).First()
		}
	}
	newClient := deps.NewClient
	if newClient == nil {
		newClient = agentclient.New
	}
	ensureModule := deps.EnsureModule
	if ensureModule == nil {
		ensureModule = nodemodule.Ensure
	}
	return &Migrator{
		seeder:       seeder,
		loadNode:     loadNode,
		newClient:    newClient,
		ensureModule: ensureModule,
	}
}

// defaultMigrator is the process-wide migrator used by Run.
var defaultMigrator = NewMigrator(Dependencies{})

// Run migrates every controller certificate with the process-wide migrator.
func Run(ctx context.Context, options Options) (Result, error) {
	return defaultMigrator.Run(ctx, options)
}

// Run walks every controller certificate in id order and migrates its material
// to the node that owns it. The controller certificate rows are only read
// unless Options.RemoveControllerMaterial asks for the verified controller
// material copy to be cleared; the rows themselves are always kept.
//
// A certificate whose owning node cannot be addressed is skipped, and any other
// failure is reported per certificate; one failure never aborts the remaining
// migration.
func (m *Migrator) Run(ctx context.Context, options Options) (Result, error) {
	db := model.UseDB()
	if db == nil {
		return Result{}, errors.New("controller database is unavailable")
	}
	// The list reads only the columns the migration needs. Selecting the
	// resource column would make the model serializer decrypt every private key
	// just to discard it: the material is loaded per record by the seeder.
	var certs []model.Cert
	if err := db.WithContext(ctx).Model(&model.Cert{}).
		Select("id", "filename", "issue_node_id", "fingerprint").
		Order("id").
		Find(&certs).Error; err != nil {
		return Result{}, fmt.Errorf("list controller certificate records: %w", err)
	}
	result := Result{DryRun: options.DryRun, Items: make([]Item, 0, len(certs))}
	state := &runState{
		targets: make(map[uint64]*nodeTarget),
		modules: make(map[uint64]bool),
	}
	for index := range certs {
		result.appendItem(m.migrateCertificate(ctx, &certs[index], state, options))
	}
	return result, nil
}

// nodeTarget is the resolved target of one owning node. The local full core is
// the nil/nil target, matching the nodemodule dispatch convention.
type nodeTarget struct {
	node   *model.Node
	client *agentclient.Client
}

// runState caches the resolved targets and activated modules of one run, so a
// bulk migration does not load the same node or activate the same module once
// per certificate.
type runState struct {
	targets map[uint64]*nodeTarget
	modules map[uint64]bool
}

// migrateCertificate processes one controller certificate and returns its
// outcome. Every error is captured in the item; the caller continues.
func (m *Migrator) migrateCertificate(ctx context.Context, cert *model.Cert, state *runState, options Options) Item {
	owningNodeID := nodeseed.OwningNodeID(cert)
	nodeKey := nodeseed.NodeKey(owningNodeID)
	item := Item{CertID: cert.ID, Filename: cert.Filename, OwningNode: owningNodeID}

	target, err := m.resolveTarget(state, owningNodeID)
	if err != nil {
		item.Status = StatusSkipped
		item.Error = err.Error()
		return item
	}
	if err := m.activateModule(ctx, state, owningNodeID, target); err != nil {
		item.Status = StatusFailed
		item.Error = err.Error()
		return item
	}
	// The record is ensured metadata-only first: the material belongs to the
	// migration primitive below, and a record seeded with material here would
	// never be reported as migrated.
	if err := m.seeder.EnsureCertificateOnOwningNode(ctx, target.node, target.client, cert, nodeseed.Options{}); err != nil {
		item.Status = StatusFailed
		item.Error = fmt.Errorf("ensure certificate record on node %s: %w", nodeKey, err).Error()
		return item
	}
	if options.DryRun {
		hasMaterial, err := m.seeder.HasMaterial(ctx, target.node, target.client, cert)
		if err != nil {
			item.Status = StatusFailed
			item.Error = fmt.Errorf("probe certificate material on node %s: %w", nodeKey, err).Error()
			return item
		}
		if hasMaterial {
			item.Status = StatusAlreadyPresent
		} else {
			item.Status = StatusMigrated
		}
		// A dry run never writes. It can only predict the removal of material
		// the owner already carries; material this run would copy cannot be
		// verified, so it is not predicted for removal.
		if options.RemoveControllerMaterial && hasMaterial {
			item.WouldRemove = true
		}
		return item
	}
	migrated, err := m.seeder.EnsureCertificateMaterial(ctx, target.node, target.client, cert)
	if err != nil {
		item.Status = StatusFailed
		item.Error = fmt.Errorf("migrate certificate material to node %s: %w", nodeKey, err).Error()
		return item
	}
	if migrated {
		item.Status = StatusMigrated
	} else {
		item.Status = StatusAlreadyPresent
	}
	if !options.RemoveControllerMaterial {
		return item
	}
	// The controller copy is only cleared after the owner reports the verified
	// material. A probe failure or a negative answer keeps the controller copy
	// and reports the certificate as failed: the migration of this certificate
	// completed, but the removal step did not.
	hasMaterial, err := m.seeder.HasMaterial(ctx, target.node, target.client, cert)
	if err != nil {
		item.Status = StatusFailed
		item.Error = fmt.Errorf("verify certificate material on node %s before removing the controller copy: %w", nodeKey, err).Error()
		return item
	}
	if !hasMaterial {
		item.Status = StatusFailed
		item.Error = fmt.Errorf("node %s does not report certificate material; controller copy kept", nodeKey).Error()
		return item
	}
	if err := m.clearControllerMaterial(ctx, cert.ID); err != nil {
		item.Status = StatusFailed
		item.Error = fmt.Errorf("clear controller certificate material migrated to node %s: %w", nodeKey, err).Error()
		return item
	}
	item.Removed = true
	return item
}

// clearControllerMaterial clears the encrypted material column of one
// controller certificate row. Only the resource column is written: the row
// stays for ARI and scheduler orchestration, and the certificate files on the
// controller host are untouched.
//
// The write is a struct UpdateColumns with Select because the resource column
// carries the json[aes] serializer. A map update would hand the struct to the
// SQL driver, and an unselected zero value would be skipped instead of cleared;
// a selected nil resource serializes to SQL NULL. UpdateColumns skips model
// hooks and the automatic updated_at write, so every other column keeps its
// value.
func (m *Migrator) clearControllerMaterial(ctx context.Context, certID uint64) error {
	db := model.UseDB()
	if db == nil {
		return errors.New("controller database is unavailable")
	}
	updates := &model.Cert{Resource: nil}
	result := db.WithContext(ctx).Model(&model.Cert{}).
		Where("id = ?", certID).
		Select("resource").
		UpdateColumns(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("controller certificate %d does not exist", certID)
	}
	return nil
}

// resolveTarget loads and validates the owning node of one certificate. The
// local full core needs no node row or agent client.
func (m *Migrator) resolveTarget(state *runState, nodeID uint64) (*nodeTarget, error) {
	if nodeID == 0 {
		return &nodeTarget{}, nil
	}
	if target, ok := state.targets[nodeID]; ok {
		return target, nil
	}
	node, err := m.loadNode(nodeID)
	if err != nil {
		return nil, fmt.Errorf("load owning node %d: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("owning node %d does not exist", nodeID)
	}
	if !node.Enabled {
		return nil, fmt.Errorf("owning node %d is disabled", nodeID)
	}
	client, err := m.newClient(node)
	if err != nil {
		return nil, fmt.Errorf("create agent client for node %d: %w", nodeID, err)
	}
	target := &nodeTarget{node: node, client: client}
	state.targets[nodeID] = target
	return target, nil
}

// activateModule installs or activates the certificate node module once per
// owning node of a run.
func (m *Migrator) activateModule(ctx context.Context, state *runState, nodeID uint64, target *nodeTarget) error {
	if state.modules[nodeID] {
		return nil
	}
	if err := m.ensureModule(ctx, target.node, target.client, ModuleName); err != nil {
		return fmt.Errorf("activate certificate node module on node %s: %w", nodeseed.NodeKey(nodeID), err)
	}
	state.modules[nodeID] = true
	return nil
}

// appendItem records one outcome in the counters and the ordered item list.
func (r *Result) appendItem(item Item) {
	r.Items = append(r.Items, item)
	switch item.Status {
	case StatusMigrated:
		r.Migrated++
	case StatusAlreadyPresent:
		r.AlreadyPresent++
	case StatusFailed:
		r.Failed++
	case StatusSkipped:
		r.Skipped++
	}
	if item.Removed {
		r.Removed++
	}
	if item.WouldRemove {
		r.WouldRemove++
	}
	r.Checked = len(r.Items)
}
