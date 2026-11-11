package noderenewal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/moduleaudit"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/uozi-tech/cosy/logger"
)

const (
	// ModuleName is the certificate node module that owns the records and runs
	// the renewal.
	ModuleName = nodeseed.ModuleName
	// ActionRenewalRun executes one renewal on the owning node.
	ActionRenewalRun = "renewal.run"
)

// ErrNotRenewed reports a successful renewal.run action that did not renew the
// certificate. The controller only dispatches a certificate it already decided
// is due, so this is an unexpected module answer.
var ErrNotRenewed = errors.New("certificate was not renewed")

// Result is the metadata a renewal.run action returns. It never carries
// certificate material: the node keeps the private key.
type Result struct {
	// OK is true when the action completed.
	OK bool `json:"ok"`
	// UID is the external identity of the node record.
	UID string `json:"uid"`
	// LegacyID is the transitional controller integer id.
	LegacyID uint64 `json:"legacy_id"`
	// Filename is the nginx configuration filename.
	Filename string `json:"filename"`
	// Domains are the renewed certificate identifiers.
	Domains []string `json:"domains"`
	// NotAfter is the new certificate expiry in RFC 3339, when reported.
	NotAfter string `json:"not_after"`
	// Renewed reports whether the certificate was actually renewed.
	Renewed bool `json:"renewed"`
	// Reason explains a not-renewed result.
	Reason string `json:"reason"`
}

// OwningNodeID returns the node that owns the certificate material: the node
// recorded in issue_node_id, or the local full core (node id 0).
func OwningNodeID(certModel *model.Cert) uint64 {
	return nodeseed.OwningNodeID(certModel)
}

// OwningNodeKey returns the node database key of the owning node.
func OwningNodeKey(certModel *model.Cert) string {
	return nodeseed.NodeKey(OwningNodeID(certModel))
}

// Options tune one renewal dispatch.
type Options struct {
	// Force asks the node to renew even when its own threshold says the
	// certificate is not due. The controller keeps the due decision (ARI or the
	// remaining-validity threshold), so a due certificate is dispatched with
	// Force set.
	Force bool
	// RenewBeforeDays is the controller threshold, passed to the node as
	// information. The controller already applied it.
	RenewBeforeDays int
	// Now is the dispatch time. Zero uses the dispatcher clock.
	Now time.Time
}

// Dependencies are the seams of a Dispatcher. The zero value uses the
// production implementation.
type Dependencies struct {
	// Runner executes the node module actions. nodemodule.Run is the default.
	Runner nodeseed.Runner
	// LoadNode loads a runtime node row by id.
	LoadNode func(id uint64) (*model.Node, error)
	// NewClient creates the agent client of a runtime node.
	NewClient func(node *model.Node) (*agentclient.Client, error)
	// EnsureModule activates the certificate node module on the owning node
	// before the record is probed, so the local full core installs the bundled
	// module and a runtime node receives it through the agent. An unavailable
	// artifact is a clear failure; renewal never falls back to a controller ACME
	// call.
	EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error
	// Now is the dispatcher clock.
	Now func() time.Time
}

// Dispatcher sends one certificate renewal to the certificate node module on
// the node that owns the certificate.
type Dispatcher struct {
	run          nodeseed.Runner
	seeder       *nodeseed.Ensurer
	loadNode     func(id uint64) (*model.Node, error)
	newClient    func(node *model.Node) (*agentclient.Client, error)
	ensureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error
	now          func() time.Time
}

// NewDispatcher returns a dispatcher for the given dependencies.
func NewDispatcher(deps Dependencies) *Dispatcher {
	runner := deps.Runner
	if runner == nil {
		runner = nodeseed.RunnerFunc(nodemodule.Run)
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
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	return &Dispatcher{
		run:          runner,
		seeder:       nodeseed.NewEnsurer(runner),
		loadNode:     loadNode,
		newClient:    newClient,
		ensureModule: ensureModule,
		now:          now,
	}
}

// defaultDispatcher is the process-wide dispatcher used by Renew.
var defaultDispatcher = NewDispatcher(Dependencies{})

// Renew dispatches a renewal with the process-wide dispatcher.
func Renew(ctx context.Context, certModel *model.Cert, options Options) (Result, error) {
	return defaultDispatcher.Renew(ctx, certModel, options)
}

// Renew dispatches one renewal to the node that owns the certificate.
//
// The owning node is the node recorded in issue_node_id, or the local full core
// (node key 0) when it is zero. The record is seeded first when the node does
// not have it yet, then the D3 migration upgrades the owner record with the
// certificate material a renewal resumes. A missing module, an unseeded record
// or missing material fails here; there is no controller ACME fallback.
func (d *Dispatcher) Renew(ctx context.Context, certModel *model.Cert, options Options) (Result, error) {
	if certModel == nil {
		return Result{}, errors.New("certificate is nil")
	}
	owningNodeID := nodeseed.OwningNodeID(certModel)
	nodeKey := nodeseed.NodeKey(owningNodeID)
	node, client, err := d.target(owningNodeID)
	if err != nil {
		return Result{}, err
	}
	if err := d.ensureModule(ctx, node, client, ModuleName); err != nil {
		return Result{}, fmt.Errorf("activate certificate node module on node %s: %w", nodeKey, err)
	}

	// The record is seeded metadata-first; the local owner also receives the
	// material with the seed. A runtime owner gets its material through the
	// explicit D3 migration below, never through a bulk seed of another node.
	seedOptions := nodeseed.Options{WithMaterial: owningNodeID == 0}
	if err := d.seeder.EnsureCertificateOnOwningNode(ctx, node, client, certModel, seedOptions); err != nil {
		return Result{}, fmt.Errorf("ensure certificate record on node %s: %w", nodeKey, err)
	}
	// D3: the controller is still the only holder of certificates issued before
	// the node database existed. Upgrade the owner record once, then verify the
	// material persisted. The controller keeps its copy until the certificate
	// HTTP surface moves to the node, so this is a copy, not a move.
	migrated, err := d.seeder.EnsureCertificateMaterial(ctx, node, client, certModel)
	if err != nil {
		return Result{}, fmt.Errorf("ensure certificate material on node %s: %w", nodeKey, err)
	}
	if migrated {
		moduleaudit.Record(ModuleName, "certs.seed.material")
		logger.Infof("Migrated certificate %d material to owning node %s", certModel.ID, nodeKey)
	}

	capability, err := BuildCapability(certModel)
	if err != nil {
		return Result{}, fmt.Errorf("build renewal capability: %w", err)
	}
	now := options.Now
	if now.IsZero() {
		now = d.now()
	}
	params, err := renewalParams(certModel, owningNodeID, capability, options, now)
	if err != nil {
		return Result{}, err
	}
	raw, err := d.run.Run(ctx, node, client, ModuleName, ActionRenewalRun, params)
	if err != nil {
		return Result{}, fmt.Errorf("renew certificate on node %s: %w", nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return Result{}, fmt.Errorf("renew certificate on node %s: %w", nodeKey, actionErr)
	}
	var result Result
	if err := json.Unmarshal(raw, &result); err != nil {
		return Result{}, fmt.Errorf("decode renewal result of node %s: %w", nodeKey, err)
	}
	if !result.Renewed {
		reason := strings.TrimSpace(result.Reason)
		if reason == "" {
			reason = "the module did not report a renewal"
		}
		return result, fmt.Errorf("%w: %s", ErrNotRenewed, reason)
	}
	return result, nil
}

// target resolves the node and the agent client of one owning node. The local
// node is nil/nil, matching the nodemodule dispatch convention.
func (d *Dispatcher) target(nodeID uint64) (*model.Node, *agentclient.Client, error) {
	if nodeID == 0 {
		return nil, nil, nil
	}
	node, err := d.loadNode(nodeID)
	if err != nil {
		return nil, nil, fmt.Errorf("load owning node %d: %w", nodeID, err)
	}
	if !node.Enabled {
		return nil, nil, fmt.Errorf("owning node %d is disabled", nodeID)
	}
	client, err := d.newClient(node)
	if err != nil {
		return nil, nil, fmt.Errorf("create agent client for node %d: %w", nodeID, err)
	}
	return node, client, nil
}

// renewalParams renders the renewal.run action parameters.
func renewalParams(certModel *model.Cert, owningNodeID uint64, capability Capability, options Options, now time.Time) (map[string]any, error) {
	nodeKey := nodeseed.NodeKey(owningNodeID)
	params := map[string]any{
		"node_key":   nodeKey,
		"uid":        nodeseed.CertificateUID(certModel.ID),
		"legacy_id":  certModel.ID,
		"filename":   certModel.Filename,
		"capability": capability,
		"options": map[string]any{
			"force":             options.Force,
			"renew_before_days": options.RenewBeforeDays,
		},
	}
	if !now.IsZero() {
		params["now"] = now.UTC().Format(time.RFC3339)
	}
	key, err := nodeseed.SealerKey(nodeKey)
	if err != nil {
		return nil, fmt.Errorf("derive node database sealing key: %w", err)
	}
	// The node re-opens the material sealed with this transitional key. The key
	// is derived from the controller crypto secret for every node during the
	// migration; node-local key provisioning replaces it before the certificate
	// route cutover.
	params["sealer_key"] = key
	return params, nil
}
