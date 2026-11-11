package noderenewal

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
)

// ActionRenewalPlan computes the node-side renewal plan.
const ActionRenewalPlan = "renewal.plan"

// PlanEntry is one certificate of a node renewal plan.
//
// The node plan is threshold-based: the module compares the recorded leaf
// certificate expiry with the remaining-validity threshold. Unlike the
// controller certificate loop it has no ARI schedule, so the controller keeps
// the ARI decision for the certificates it still owns.
type PlanEntry struct {
	// UID is the external record identity.
	UID string
	// LegacyID is the transitional controller integer id when the node reports
	// one. The renewal.plan action currently reports no legacy id, so it is nil
	// and the caller matches the entry to a listed record by UID.
	LegacyID *uint64
	// Filename is the nginx configuration filename.
	Filename string
	// Domains lists the certificate domains.
	Domains []string
	// Due reports whether the certificate expires within the threshold.
	Due bool
	// NotAfter is the parsed certificate expiry, nil when the file is missing or
	// unreadable.
	NotAfter *time.Time
	// Reason explains a missing or unreadable file, or why the certificate is
	// due.
	Reason string
}

// planResponse is the renewal.plan response shape. Only the fields the
// controller consumes are decoded.
type planResponse struct {
	Entries []planRecord `json:"entries"`
}

// planRecord is one renewal.plan entry on the wire.
type planRecord struct {
	UID      string     `json:"uid"`
	LegacyID *int64     `json:"legacy_id"`
	Filename string     `json:"filename"`
	Domains  []string   `json:"domains"`
	Due      bool       `json:"due"`
	NotAfter *time.Time `json:"not_after"`
	Reason   string     `json:"reason"`
}

// Plan computes the renewal plan of one node through renewal.plan.
//
// The certificate node module is activated first, so a node that does not host
// it yet receives it. The action reads the certificate files recorded in the
// node database; it never reads controller certificate rows and never seeds a
// record or material. node may be nil for the local full core.
func Plan(ctx context.Context, node *model.Node, client *agentclient.Client, renewBeforeDays int, now time.Time) ([]PlanEntry, error) {
	return defaultDispatcher.Plan(ctx, node, client, renewBeforeDays, now)
}

// Plan computes the renewal plan of one node.
func (d *Dispatcher) Plan(ctx context.Context, node *model.Node, client *agentclient.Client, renewBeforeDays int, now time.Time) ([]PlanEntry, error) {
	nodeKey, err := d.activate(ctx, node, client)
	if err != nil {
		return nil, err
	}
	params := map[string]any{
		"node_key":          nodeKey,
		"renew_before_days": renewBeforeDays,
	}
	if !now.IsZero() {
		params["now"] = now.UTC().Format(time.RFC3339)
	}
	raw, err := d.run.Run(ctx, node, client, ModuleName, ActionRenewalPlan, params)
	if err != nil {
		return nil, fmt.Errorf("plan certificate renewal on node %s: %w", nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		return nil, fmt.Errorf("plan certificate renewal on node %s: %w", nodeKey, actionErr)
	}
	var response planResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("decode certificate renewal plan of node %s: %w", nodeKey, err)
	}
	entries := make([]PlanEntry, 0, len(response.Entries))
	for _, record := range response.Entries {
		entry := PlanEntry{
			UID:      record.UID,
			Filename: record.Filename,
			Domains:  record.Domains,
			Due:      record.Due,
			NotAfter: record.NotAfter,
			Reason:   record.Reason,
		}
		if entry.Domains == nil {
			entry.Domains = []string{}
		}
		if record.LegacyID != nil {
			if *record.LegacyID < 0 {
				return nil, fmt.Errorf("node %s reported a negative legacy id %d in its renewal plan", nodeKey, *record.LegacyID)
			}
			legacyID := uint64(*record.LegacyID)
			entry.LegacyID = &legacyID
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// activate ensures the certificate node module on the dispatch target and
// returns the node database key. The local full core is a nil node or a
// non-runtime node row, matching the module dispatch convention.
func (d *Dispatcher) activate(ctx context.Context, node *model.Node, client *agentclient.Client) (string, error) {
	nodeKey, err := nodeKeyOf(node)
	if err != nil {
		return "", err
	}
	if err := d.ensureModule(ctx, node, client, ModuleName); err != nil {
		return "", fmt.Errorf("activate certificate node module on node %s: %w", nodeKey, err)
	}
	return nodeKey, nil
}

// nodeKeyOf returns the node database key of an explicit dispatch target.
func nodeKeyOf(node *model.Node) (string, error) {
	if node == nil || node.Kind != model.NodeKindRuntime {
		return nodeseed.LocalNodeKey, nil
	}
	if node.ID == 0 {
		return "", fmt.Errorf("runtime node id is required")
	}
	return nodeseed.NodeKey(node.ID), nil
}
