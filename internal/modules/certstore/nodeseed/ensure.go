package nodeseed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
)

// Module and action names of the certificate node module.
const (
	// ModuleName is the node module that owns the certificate records.
	ModuleName = certnode.ModuleName
	// ActionSeed imports the controller snapshot into the node database.
	ActionSeed = "certs.seed"
	// ActionStatus reports the node database path, counts and schema versions.
	ActionStatus = "certs.status"
	// ActionGet reads one certificate record, used to probe whether the record
	// of a renewal exists on the node.
	ActionGet = "certs.get"
	// ActionMaterialStatus reports whether a node record carries sealed
	// material without decrypting it.
	ActionMaterialStatus = "certs.material_status"
)

// Runner executes one module action on the selected node. nodemodule.Run is
// the production implementation; tests provide a fake so the seeder can be
// exercised without an agent.
type Runner interface {
	Run(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error)
}

// RunnerFunc adapts a function to Runner.
type RunnerFunc func(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error)

// Run implements Runner.
func (f RunnerFunc) Run(ctx context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	return f(ctx, node, client, name, action, params)
}

// Ensurer seeds node certificate databases through one Runner and remembers
// the nodes seeded by this process, so a busy controller does not ask for
// certs.status on every request.
type Ensurer struct {
	run Runner

	mu     sync.Mutex
	seeded map[uint64]struct{}
}

// NewEnsurer returns an Ensurer that uses runner for module actions.
func NewEnsurer(runner Runner) *Ensurer {
	if runner == nil {
		runner = RunnerFunc(nodemodule.Run)
	}
	return &Ensurer{run: runner, seeded: make(map[uint64]struct{})}
}

var defaultEnsurer = NewEnsurer(RunnerFunc(nodemodule.Run))

// EnsureNodeSeeded makes sure the controller certificate metadata has reached
// the node database before the controller renews or lists certificates through
// the node module. It seeds metadata only.
func EnsureNodeSeeded(ctx context.Context, node *model.Node, client *agentclient.Client) error {
	return defaultEnsurer.EnsureNodeSeeded(ctx, node, client)
}

// EnsureLocalSeeded makes sure the controller certificate metadata has reached
// the local full core's node database. The local node is the controller, so
// every record it owns belongs to it.
func EnsureLocalSeeded(ctx context.Context) error {
	return defaultEnsurer.EnsureLocalSeeded(ctx)
}

// EnsureCertificateOnOwningNode makes sure the record of one certificate
// exists on the node that owns it before a renewal action addresses it.
func EnsureCertificateOnOwningNode(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert, options Options) error {
	return defaultEnsurer.EnsureCertificateOnOwningNode(ctx, node, client, cert, options)
}

// EnsureNodeSeeded seeds one runtime node with metadata only.
func (e *Ensurer) EnsureNodeSeeded(ctx context.Context, node *model.Node, client *agentclient.Client) error {
	return e.EnsureNodeSeededWithOptions(ctx, node, client, Options{})
}

// EnsureNodeSeededWithOptions seeds one runtime node. The options decide
// whether certificate material travels with the metadata; the default is
// metadata only.
//
// The decision uses the module's certs.status certificate count, so the
// controller never writes a marker row: an empty node database is seeded, a
// non-empty one is left alone. Seeding is idempotent because certs.seed upserts
// by identity, and a failed attempt is retried because the node is not
// remembered as seeded.
func (e *Ensurer) EnsureNodeSeededWithOptions(ctx context.Context, node *model.Node, client *agentclient.Client, options Options) error {
	if node == nil || node.Kind != model.NodeKindRuntime {
		return nil
	}
	return e.ensure(ctx, node.ID, NodeKey(node.ID), node, client, options)
}

// EnsureLocalSeeded seeds the local full core with metadata only.
func (e *Ensurer) EnsureLocalSeeded(ctx context.Context) error {
	return e.EnsureLocalSeededWithOptions(ctx, Options{})
}

// EnsureLocalSeededWithOptions seeds the local full core (node key zero). It
// uses node id zero as the in-process marker; controller node rows start at
// one.
func (e *Ensurer) EnsureLocalSeededWithOptions(ctx context.Context, options Options) error {
	const localNodeID uint64 = 0
	return e.ensure(ctx, localNodeID, LocalNodeKey, nil, nil, options)
}

// ensure runs the status-then-seed decision for one node.
func (e *Ensurer) ensure(ctx context.Context, marker uint64, nodeKey string, node *model.Node, client *agentclient.Client, options Options) error {
	if e.isSeeded(marker) {
		return nil
	}
	rawStatus, err := e.run.Run(ctx, node, client, ModuleName, ActionStatus, map[string]any{"node_key": nodeKey})
	if err != nil {
		return fmt.Errorf("read certificate node database status: %w", err)
	}
	hasRecords, err := nodeHasCertificates(rawStatus)
	if err != nil {
		return fmt.Errorf("read certificate node database status: %w", err)
	}
	if !hasRecords {
		seed, err := Build(ctx, marker, options)
		if err != nil {
			return fmt.Errorf("build certificate node seed: %w", err)
		}
		if err := e.seed(ctx, node, client, nodeKey, seed, options.AllowNonLocalMaterial); err != nil {
			return err
		}
	}
	e.markSeeded(marker)
	return nil
}

// EnsureCertificateOnOwningNode seeds the record of one certificate when the
// owning node does not have it yet.
//
// The check reads certs.get before it writes, so an existing record is never
// re-seeded: a repeated seed would overwrite certificate material that the node
// renewed itself. A node that reports any other error than a missing record
// fails the check; the renewal then fails with a clear error instead of falling
// back to controller ACME execution.
func (e *Ensurer) EnsureCertificateOnOwningNode(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert, options Options) error {
	if cert == nil {
		return errors.New("certificate is nil")
	}
	owningNodeID := OwningNodeID(cert)
	nodeKey := NodeKey(owningNodeID)
	uid := CertificateUID(cert.ID)
	raw, err := e.run.Run(ctx, node, client, ModuleName, ActionGet, map[string]any{
		"node_key": nodeKey,
		"uid":      uid,
	})
	if err != nil {
		return fmt.Errorf("read certificate record on node %s: %w", nodeKey, err)
	}
	if actionErr := ModuleActionError(raw); actionErr != nil {
		if !IsRecordNotFound(actionErr) {
			return fmt.Errorf("read certificate record on node %s: %w", nodeKey, actionErr)
		}
		seed, buildErr := BuildRecord(ctx, cert.ID, options)
		if buildErr != nil {
			return fmt.Errorf("build certificate node seed: %w", buildErr)
		}
		if seedErr := e.seed(ctx, node, client, nodeKey, seed, options.AllowNonLocalMaterial); seedErr != nil {
			return seedErr
		}
	}
	return nil
}

// EnsureCertificateMaterial makes sure the owning node record carries the
// certificate material a renewal needs. It is the transitional D3 migration:
// the controller still holds the only copy until the certificate HTTP surface
// moves to the node, so an owner record seeded metadata-only is upgraded once.
//
// It never sends material to a node other than the owner and returns true when
// it migrated a record. The controller side keeps its copy until the route
// cutover, so this is a copy, not a move.
func (e *Ensurer) EnsureCertificateMaterial(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert) (bool, error) {
	if cert == nil {
		return false, errors.New("certificate is nil")
	}
	nodeKey := NodeKey(OwningNodeID(cert))
	status, err := e.readMaterialStatus(ctx, node, client, nodeKey, cert.ID)
	if err != nil {
		return false, err
	}
	if status.HasMaterial {
		return false, nil
	}
	seed, err := BuildRecord(ctx, cert.ID, Options{WithMaterial: true, AllowNonLocalMaterial: true})
	if err != nil {
		return false, fmt.Errorf("build certificate material seed: %w", err)
	}
	if !seed.HasMaterial() {
		return false, fmt.Errorf("certificate %d has no controller material to migrate", cert.ID)
	}
	if err := e.seed(ctx, node, client, nodeKey, seed, true); err != nil {
		return false, err
	}
	status, err = e.readMaterialStatus(ctx, node, client, nodeKey, cert.ID)
	if err != nil {
		return false, err
	}
	if !status.HasMaterial {
		return false, errors.New("certificate material migration did not persist on the node")
	}
	if cert.Fingerprint != "" && status.Fingerprint != "" && !strings.EqualFold(cert.Fingerprint, status.Fingerprint) {
		return false, fmt.Errorf("certificate material fingerprint mismatch on node %s: controller %s, node %s", nodeKey, cert.Fingerprint, status.Fingerprint)
	}
	return true, nil
}

// HasMaterial reports whether the owner record of one certificate already
// carries sealed certificate material. It is read-only: it probes
// certs.material_status and never seeds or verifies material, so an operator can
// dry-run the material migration without writing to the node database.
func (e *Ensurer) HasMaterial(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert) (bool, error) {
	if cert == nil {
		return false, errors.New("certificate is nil")
	}
	nodeKey := NodeKey(OwningNodeID(cert))
	status, err := e.readMaterialStatus(ctx, node, client, nodeKey, cert.ID)
	if err != nil {
		return false, err
	}
	return status.HasMaterial, nil
}

// HasMaterial reports whether the owner record of one certificate already
// carries sealed certificate material, using the process-wide Ensurer.
func HasMaterial(ctx context.Context, node *model.Node, client *agentclient.Client, cert *model.Cert) (bool, error) {
	return defaultEnsurer.HasMaterial(ctx, node, client, cert)
}

// readMaterialStatus runs certs.material_status for one controller record.
func (e *Ensurer) readMaterialStatus(ctx context.Context, node *model.Node, client *agentclient.Client, nodeKey string, certID uint64) (certnode.MaterialStatus, error) {
	raw, err := e.run.Run(ctx, node, client, ModuleName, ActionMaterialStatus, map[string]any{
		"node_key": nodeKey,
		"uid":      CertificateUID(certID),
	})
	if err != nil {
		return certnode.MaterialStatus{}, fmt.Errorf("read certificate material state on node %s: %w", nodeKey, err)
	}
	if actionErr := ModuleActionError(raw); actionErr != nil {
		return certnode.MaterialStatus{}, fmt.Errorf("read certificate material state on node %s: %w", nodeKey, actionErr)
	}
	var payload struct {
		Status certnode.MaterialStatus `json:"status"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return certnode.MaterialStatus{}, fmt.Errorf("decode certificate material state on node %s: %w", nodeKey, err)
	}
	return payload.Status, nil
}

// seed sends one seed to a node. A seed that carries certificate material is
// only allowed for the local node, and only then does it need the optional
// controller-derived sealing key.
func (e *Ensurer) seed(ctx context.Context, node *model.Node, client *agentclient.Client, nodeKey string, seed *Seed, allowNonLocalMaterial bool) error {
	params, err := seedParams(seed, nodeKey, allowNonLocalMaterial)
	if err != nil {
		return err
	}
	if _, err := e.run.Run(ctx, node, client, ModuleName, ActionSeed, params); err != nil {
		return fmt.Errorf("seed certificate node database: %w", err)
	}
	return nil
}

// seedParams renders the certs.seed parameters and enforces the material
// policy: material only travels to the node that owns the record, the default
// is the local node, and an explicit migration may target another owner. A
// seed with material carries the controller-derived sealing key.
func seedParams(seed *Seed, nodeKey string, allowNonLocalMaterial bool) (map[string]any, error) {
	params := seed.Params(nodeKey)
	if !seed.HasMaterial() {
		return params, nil
	}
	if nodeKey != LocalNodeKey && !allowNonLocalMaterial {
		return nil, fmt.Errorf("refusing to seed certificate material to node %s: material is only seeded to its owning node through an explicit migration", nodeKey)
	}
	key, err := SealerKey(nodeKey)
	if err != nil {
		return nil, fmt.Errorf("derive node database sealing key: %w", err)
	}
	params["sealer_key"] = key
	return params, nil
}

func (e *Ensurer) isSeeded(nodeID uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.seeded[nodeID]
	return ok
}

func (e *Ensurer) markSeeded(nodeID uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seeded[nodeID] = struct{}{}
}

// reset forgets the in-process seed markers. Tests use it to exercise the
// decision again on the same Ensurer.
func (e *Ensurer) reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seeded = make(map[uint64]struct{})
}

// nodeHasCertificates reports whether a certs.status result says the node
// database already contains certificate records. It accepts the documented
// {"counts":{"certificates":N}} shape and a flat result with the count at the
// top level, so a small change in the module's status rendering does not cause
// a second seed.
func nodeHasCertificates(raw []byte) (bool, error) {
	if err := ModuleActionError(raw); err != nil {
		return false, err
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false, fmt.Errorf("decode status result: %w", err)
	}
	if countsRaw, ok := payload["counts"]; ok {
		var counts map[string]int64
		if json.Unmarshal(countsRaw, &counts) == nil {
			return counts["certificates"] > 0, nil
		}
	}
	if value, ok := payload["certificates"]; ok {
		var count int64
		if json.Unmarshal(value, &count) == nil {
			return count > 0, nil
		}
	}
	return false, nil
}

// IsRecordNotFound reports whether a node module error means the certificate
// record does not exist. The module transports certshard.ErrNotFound as an
// error string, so the check is textual and case-insensitive.
func IsRecordNotFound(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "not found")
}

// ModuleActionError returns the failure a node module action reported in its
// result. A result without an ok field, or with ok=true, is not an error.
func ModuleActionError(raw []byte) error {
	var payload struct {
		Ok      *bool  `json:"ok"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	if payload.Ok == nil || *payload.Ok {
		return nil
	}
	message := strings.TrimSpace(payload.Error)
	if message == "" {
		message = strings.TrimSpace(payload.Message)
	}
	if message == "" {
		message = "module reported failure"
	}
	return errors.New(message)
}
