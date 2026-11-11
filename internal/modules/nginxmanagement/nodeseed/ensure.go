package nodeseed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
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

// Ensurer seeds node databases through one Runner and remembers the nodes
// seeded by this process, so a busy API does not ask for db.status on every
// request.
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

// EnsureNodeSeeded makes sure the controller records have reached the node
// database before the first request is dispatched to the node module.
//
// The decision uses the module's own db.status counts, so the controller never
// writes a marker row: an empty node database is seeded, a non-empty one is
// left alone. Seeding is idempotent because db.seed upserts by record
// identity, and a failed attempt is retried by the next request because the
// node is not remembered as seeded.
func EnsureNodeSeeded(ctx context.Context, node *model.Node, client *agentclient.Client) error {
	return defaultEnsurer.EnsureNodeSeeded(ctx, node, client)
}

// LocalNodeKey is the node key of the local full core: it is the controller
// itself, so no separate node row exists.
const LocalNodeKey = "0"

// EnsureLocalSeeded makes sure the controller records have reached the local
// full core's node database before the first request is dispatched to the
// local node module. The local node is the controller, so every record is
// seeded; the same db.status counts marker keeps it idempotent.
func EnsureLocalSeeded(ctx context.Context) error {
	return defaultEnsurer.EnsureLocalSeeded(ctx)
}

// EnsureLocalSeeded is EnsureLocalSeeded on one Ensurer. It uses node id zero
// as the in-process marker; controller node rows start at one.
func (e *Ensurer) EnsureLocalSeeded(ctx context.Context) error {
	const localNodeID uint64 = 0
	if e.isSeeded(localNodeID) {
		return nil
	}
	rawStatus, err := e.run.Run(ctx, nil, nil, ModuleName, ActionStatus, map[string]any{"node_key": LocalNodeKey})
	if err != nil {
		return fmt.Errorf("read local node database status: %w", err)
	}
	hasRecords, err := nodeHasRecords(rawStatus)
	if err != nil {
		return fmt.Errorf("read local node database status: %w", err)
	}
	if !hasRecords {
		seed, err := BuildLocal(ctx)
		if err != nil {
			return fmt.Errorf("build local seed: %w", err)
		}
		if _, err := e.run.Run(ctx, nil, nil, ModuleName, ActionSeed, seed.Params(LocalNodeKey)); err != nil {
			return fmt.Errorf("seed local node database: %w", err)
		}
	}
	e.markSeeded(localNodeID)
	return nil
}

// EnsureNodeSeeded is EnsureNodeSeeded on one Ensurer.
func (e *Ensurer) EnsureNodeSeeded(ctx context.Context, node *model.Node, client *agentclient.Client) error {
	if node == nil || node.Kind != model.NodeKindRuntime {
		return nil
	}
	if e.isSeeded(node.ID) {
		return nil
	}
	nodeKey := NodeKey(node.ID)
	rawStatus, err := e.run.Run(ctx, node, client, ModuleName, ActionStatus, map[string]any{"node_key": nodeKey})
	if err != nil {
		return fmt.Errorf("read node database status: %w", err)
	}
	hasRecords, err := nodeHasRecords(rawStatus)
	if err != nil {
		return fmt.Errorf("read node database status: %w", err)
	}
	if !hasRecords {
		seed, err := Build(ctx, node.ID)
		if err != nil {
			return fmt.Errorf("build node seed: %w", err)
		}
		if _, err := e.run.Run(ctx, node, client, ModuleName, ActionSeed, seed.Params(nodeKey)); err != nil {
			return fmt.Errorf("seed node database: %w", err)
		}
	}
	e.markSeeded(node.ID)
	return nil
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

// seedCollectionNames are the db.status count keys that prove the node
// database already holds controller records.
var seedCollectionNames = []string{
	"namespaces", "sites", "streams", "access_lists", "upstream_configs",
	"site_configs", "site_health_alert_states", "certificates",
}

// nodeHasRecords reports whether a db.status result says the node database
// already contains seeded records. It accepts the documented
// {"counts":{...}} shape and a flat result with the count keys at the top
// level, so a small change in the module's status rendering does not cause a
// second seed.
func nodeHasRecords(raw []byte) (bool, error) {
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
			return sumSeedCounts(counts) > 0, nil
		}
	}
	sum := int64(0)
	for _, name := range seedCollectionNames {
		value, ok := payload[name]
		if !ok {
			continue
		}
		var count int64
		if json.Unmarshal(value, &count) == nil {
			sum += count
		}
	}
	return sum > 0, nil
}

func sumSeedCounts(counts map[string]int64) int64 {
	sum := int64(0)
	for _, name := range seedCollectionNames {
		sum += counts[name]
	}
	return sum
}
