// Package sitecheckstate reads and writes the site-check health alert
// transition state through the nginx-management-node module. The node database
// owns the state, so a missing module or an unseeded local node is a hard
// error; there is deliberately no controller-table fallback.
//
// The client always targets the local full core (node key 0). The site checker
// runs on the controller, which for its own sites is the local node, so no
// remote node dispatch is involved.
package sitecheckstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/nginxmanagement/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/model"
)

const (
	// ModuleName is the module that owns the node-side alert state.
	ModuleName = nodeseed.ModuleName
	// ActionGet returns one site's alert state, or found=false.
	ActionGet = "sitecheck.state_get"
	// ActionUpsert creates or updates the alert state of one site key.
	ActionUpsert = "sitecheck.state_upsert"
)

// Runner executes one module action. nodemodule.Run is the production
// implementation; tests provide a fake.
type Runner = nodeseed.Runner

// EnsureModule installs or activates a module on the selected node.
// nodemodule.Ensure is the production implementation.
type EnsureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error

// Dependencies are the seams of a Client. The zero value uses the production
// implementation.
type Dependencies struct {
	// Runner executes module actions. nodemodule.Run is the default.
	Runner Runner
	// EnsureModule activates the node module. nodemodule.Ensure is the default.
	EnsureModule EnsureModule
	// Seeder seeds the local node database. A seeder over Runner is the
	// default.
	Seeder *nodeseed.Ensurer
}

// Client reads and writes alert state of the local full core through the node
// module.
type Client struct {
	run          Runner
	ensureModule EnsureModule
	seeder       *nodeseed.Ensurer
}

// New returns a client for the given dependencies.
func New(deps Dependencies) *Client {
	runner := deps.Runner
	if runner == nil {
		runner = nodeseed.RunnerFunc(nodemodule.Run)
	}
	ensureModule := deps.EnsureModule
	if ensureModule == nil {
		ensureModule = nodemodule.Ensure
	}
	seeder := deps.Seeder
	if seeder == nil {
		seeder = nodeseed.NewEnsurer(runner)
	}
	return &Client{run: runner, ensureModule: ensureModule, seeder: seeder}
}

// defaultClient is the process-wide client used by the package helpers. It is
// a variable so a test can replace the whole chain.
var defaultClient = New(Dependencies{})

// Default returns the process-wide client.
func Default() *Client {
	return defaultClient
}

// state is the module wire shape. It carries no row timestamps: the alert
// logic only needs the fields it decides on.
type state struct {
	ID                  uint64     `json:"id"`
	SiteKey             string     `json:"site_key"`
	LastStatus          string     `json:"last_status"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	FailureNotified     bool       `json:"failure_notified"`
	LastNotifiedAt      *time.Time `json:"last_notified_at"`
}

// stateFromModel converts one controller model record to the wire shape.
func stateFromModel(in *model.SiteHealthAlertState) state {
	return state{
		ID:                  in.ID,
		SiteKey:             in.SiteKey,
		LastStatus:          in.LastStatus,
		ConsecutiveFailures: in.ConsecutiveFailures,
		FailureNotified:     in.FailureNotified,
		LastNotifiedAt:      in.LastNotifiedAt,
	}
}

// toModel converts one wire record to the controller model.
func (s state) toModel() *model.SiteHealthAlertState {
	return &model.SiteHealthAlertState{
		Model:               model.Model{ID: s.ID},
		SiteKey:             s.SiteKey,
		LastStatus:          s.LastStatus,
		ConsecutiveFailures: s.ConsecutiveFailures,
		FailureNotified:     s.FailureNotified,
		LastNotifiedAt:      s.LastNotifiedAt,
	}
}

// Get returns the alert state of siteKey. A site without a stored state
// reports found=false and no error: the first evaluation of a site has no
// state yet.
func (c *Client) Get(ctx context.Context, siteKey string) (*model.SiteHealthAlertState, bool, error) {
	var result struct {
		OK    bool  `json:"ok"`
		Found bool  `json:"found"`
		State state `json:"state"`
	}
	if err := c.call(ctx, ActionGet, map[string]any{"site_key": siteKey}, &result); err != nil {
		return nil, false, err
	}
	if !result.OK {
		return nil, false, fmt.Errorf("node reported %s without ok", ActionGet)
	}
	if !result.Found {
		return nil, false, nil
	}
	return result.State.toModel(), true, nil
}

// Save creates or updates the alert state of one site key. The node database
// keeps the record identity, so the saved state adopts the stored id.
func (c *Client) Save(ctx context.Context, alertState *model.SiteHealthAlertState) error {
	if alertState == nil {
		return errors.New("site health alert state is required")
	}
	var result struct {
		OK    bool  `json:"ok"`
		State state `json:"state"`
	}
	params := map[string]any{"state": stateFromModel(alertState)}
	if err := c.call(ctx, ActionUpsert, params, &result); err != nil {
		return err
	}
	if !result.OK {
		return fmt.Errorf("node reported %s without ok", ActionUpsert)
	}
	alertState.ID = result.State.ID
	return nil
}

// call activates the module, seeds the local node database when needed, runs
// one alert-state action and decodes its result. Every failure is returned to
// the caller unchanged in meaning; the client never reads the controller
// database as a fallback.
func (c *Client) call(ctx context.Context, action string, params map[string]any, out any) error {
	if c == nil {
		return errors.New("site-check state client is nil")
	}
	if err := c.ensureModule(ctx, nil, nil, ModuleName); err != nil {
		return fmt.Errorf("activate %s module: %w", ModuleName, err)
	}
	if err := c.seeder.EnsureLocalSeeded(ctx); err != nil {
		return fmt.Errorf("seed local node database: %w", err)
	}
	params["node_key"] = nodeseed.LocalNodeKey
	raw, err := c.run.Run(ctx, nil, nil, ModuleName, action, params)
	if err != nil {
		return fmt.Errorf("run %s on node %s: %w", action, nodeseed.LocalNodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return fmt.Errorf("run %s on node %s: %w", action, nodeseed.LocalNodeKey, actionErr)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s result: %w", action, err)
	}
	return nil
}
