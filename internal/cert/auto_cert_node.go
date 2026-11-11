package cert

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/noderenewal"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/internal/nodemodule"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/internal/translation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/uozi-tech/cosy/logger"
)

// autoCertNodeOnlyPass is the seam the AutoCert worker uses to run the
// node-only renewal pass after the controller certificate loop. Tests replace
// it to observe the call.
var autoCertNodeOnlyPass = autoCertNodeOnly

// autoCertNodeOnlyDependencies are the seams of the node-only renewal pass. The
// production values read the controller database only to build the covered set
// and to enumerate enabled runtime nodes; everything else goes through the
// certificate node module and no controller certificate row is written.
var autoCertNodeOnlyDependencies = struct {
	loadCoverage func() (autoCertNodeCoverage, error)
	loadNodes    func() ([]*model.Node, error)
	newClient    func(node *model.Node) (*agentclient.Client, error)
	ensureModule func(ctx context.Context, node *model.Node, client *agentclient.Client, name string) error
	listAutoCert func(ctx context.Context, node *model.Node, client *agentclient.Client) ([]nodeapi.Certificate, error)
	plan         func(ctx context.Context, node *model.Node, client *agentclient.Client, renewBeforeDays int, now time.Time) ([]noderenewal.PlanEntry, error)
	renewRecord  func(ctx context.Context, node *model.Node, client *agentclient.Client, record nodeapi.Certificate, options noderenewal.Options) (noderenewal.Result, error)
}{
	loadCoverage: loadAutoCertNodeCoverage,
	loadNodes:    loadEnabledRuntimeNodes,
	newClient:    agentclient.New,
	ensureModule: nodemodule.Ensure,
	listAutoCert: nodeapi.ListAutoCert,
	plan:         noderenewal.Plan,
	renewRecord:  noderenewal.RenewRecord,
}

// autoCertNodeCoverage records the controller certificate rows the existing
// controller loop owns, keyed by owning node id and transitional legacy id. A
// node record whose legacy id matches a controller row of the same node is a
// seeded record: the controller keeps the ARI/threshold decision for it, so the
// node-only pass must not renew it a second time.
type autoCertNodeCoverage map[uint64]map[uint64]struct{}

// covers reports whether a controller row already owns the node record.
func (c autoCertNodeCoverage) covers(nodeID, legacyID uint64) bool {
	if legacyID == 0 {
		// A record without a legacy id cannot have been seeded from a
		// controller row, because every controller row has an id.
		return false
	}
	legacyIDs, ok := c[nodeID]
	if !ok {
		return false
	}
	_, ok = legacyIDs[legacyID]
	return ok
}

// loadAutoCertNodeCoverage reads the identity of every controller certificate
// row. It only reads; the node-only pass never writes the controller table.
func loadAutoCertNodeCoverage() (autoCertNodeCoverage, error) {
	db := model.UseDB()
	if db == nil {
		return nil, fmt.Errorf("controller database is unavailable")
	}
	var rows []model.Cert
	if err := db.Model(&model.Cert{}).
		Select("id, COALESCE(issue_node_id, 0) AS issue_node_id").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list controller certificate rows: %w", err)
	}
	coverage := make(autoCertNodeCoverage)
	for _, row := range rows {
		legacyIDs, ok := coverage[row.IssueNodeID]
		if !ok {
			legacyIDs = make(map[uint64]struct{})
			coverage[row.IssueNodeID] = legacyIDs
		}
		legacyIDs[row.ID] = struct{}{}
	}
	return coverage, nil
}

// loadEnabledRuntimeNodes returns every enabled runtime node. The local full
// core is not a node row and is always scanned through node key zero.
func loadEnabledRuntimeNodes() ([]*model.Node, error) {
	db := model.UseDB()
	if db == nil {
		return nil, fmt.Errorf("controller database is unavailable")
	}
	var nodes []*model.Node
	if err := db.Where("kind = ? AND enabled = ?", model.NodeKindRuntime, true).Find(&nodes).Error; err != nil {
		return nil, fmt.Errorf("list enabled runtime nodes: %w", err)
	}
	return nodes, nil
}

// autoCertNodeOnly renews the certificates that exist only in a node database.
//
// It runs after the controller certificate loop. The controller loop stays
// authoritative for every record that still has a controller certificate row
// (ARI for short-lived certificates, otherwise the remaining-validity
// threshold). This pass only addresses the local full core (node key 0) and the
// enabled runtime nodes, skips seeded records, and uses the node-side
// threshold-only renewal plan. One failed node or record never aborts the pass,
// and there is no controller row or controller ACME fallback.
func autoCertNodeOnly() {
	coverage, err := autoCertNodeOnlyDependencies.loadCoverage()
	if err != nil {
		logger.Errorf("Skip node-only certificate renewal: %v", err)
		return
	}
	nodes, err := autoCertNodeOnlyDependencies.loadNodes()
	if err != nil {
		logger.Errorf("Skip node-only certificate renewal: %v", err)
		return
	}
	now := time.Now()
	renewBeforeDays := settings.CertSettings.GetCertRenewalInterval()

	// The local full core has no node row; it is node key zero.
	autoCertNodeOnlyForNode(coverage, nil, nil, renewBeforeDays, now)
	for _, node := range nodes {
		if node == nil {
			continue
		}
		client, err := autoCertNodeOnlyDependencies.newClient(node)
		if err != nil {
			logger.Warnf("Skip node-only certificate renewal on node %s: %v", nodeseed.NodeKey(node.ID), err)
			continue
		}
		autoCertNodeOnlyForNode(coverage, node, client, renewBeforeDays, now)
	}
}

// autoCertNodeOnlyForNode renews the due node-only records of one node. A node
// whose module is unavailable is skipped and logged; every other failure is
// handled per record.
func autoCertNodeOnlyForNode(coverage autoCertNodeCoverage, node *model.Node, client *agentclient.Client, renewBeforeDays int, now time.Time) {
	nodeID, nodeKey := nodeOnlyTarget(node)
	ctx, cancel := context.WithTimeout(context.Background(), nodeIssueTimeout)
	if err := autoCertNodeOnlyDependencies.ensureModule(ctx, node, client, nodeapi.ModuleName); err != nil {
		cancel()
		logger.Warnf("Skip node-only certificate renewal on node %s: certificate node module is unavailable: %v", nodeKey, err)
		return
	}
	records, err := autoCertNodeOnlyDependencies.listAutoCert(ctx, node, client)
	if err != nil {
		cancel()
		logger.Errorf("List auto-cert certificates on node %s for node-only renewal: %v", nodeKey, err)
		return
	}
	if len(records) == 0 {
		cancel()
		return
	}
	entries, err := autoCertNodeOnlyDependencies.plan(ctx, node, client, renewBeforeDays, now)
	cancel()
	if err != nil {
		logger.Errorf("Plan node-only certificate renewal on node %s: %v", nodeKey, err)
		return
	}
	plan := indexNodeOnlyPlan(entries)
	for _, record := range records {
		autoCertNodeOnlyRecord(coverage, node, client, nodeID, nodeKey, plan, record, renewBeforeDays, now)
	}
}

// autoCertNodeOnlyRecord renews one node-only record when it is due and not
// covered by a controller row, and records the notification of the outcome.
func autoCertNodeOnlyRecord(coverage autoCertNodeCoverage, node *model.Node, client *agentclient.Client, nodeID uint64, nodeKey string, plan nodeOnlyPlan, record nodeapi.Certificate, renewBeforeDays int, now time.Time) {
	if coverage.covers(nodeID, record.LegacyID) {
		// A controller row owns the record; the ARI/threshold controller loop
		// already decided it.
		return
	}
	entry, ok := plan.lookup(record)
	if !ok {
		logger.Warnf("Skip node-only certificate %s on node %s: it is missing from the node renewal plan",
			nodeOnlyRecordIdentity(record), nodeKey)
		return
	}
	if !entry.Due {
		return
	}
	name := nodeOnlyCertificateName(record, nodeKey)
	logger.Info(translation.C("[Nginx UI] Renewing node-only certificate %{name} from node %{node}", map[string]any{
		"name": name,
		"node": nodeKey,
	}).ToString())

	ctx, cancel := context.WithTimeout(context.Background(), autoRenewDispatchTimeout)
	defer cancel()
	result, err := autoCertNodeOnlyDependencies.renewRecord(ctx, node, client, record, noderenewal.Options{
		Force:           true,
		RenewBeforeDays: renewBeforeDays,
		Now:             now,
	})
	if err != nil {
		logger.Errorf("Renew node-only certificate %s: %v", name, err)
		notification.Error("Renew Certificate Error", "Certificate %{name} renewal failed: %{error}",
			buildNodeOnlyNotificationDetails(name, record, nodeKey, err))
		return
	}
	autoCertNodeOnlyRenewed(name, record, nodeKey, result)
}

// autoCertNodeOnlyRenewed logs and notifies one successful node-only renewal.
func autoCertNodeOnlyRenewed(name string, record nodeapi.Certificate, nodeKey string, result noderenewal.Result) {
	if result.NotAfter != "" {
		logger.Info(translation.C("[Nginx UI] Node-only certificate %{name} renewed on node %{node}, expires at %{not_after}", map[string]any{
			"name":      name,
			"node":      nodeKey,
			"not_after": result.NotAfter,
		}).ToString())
	} else {
		logger.Info(translation.C("[Nginx UI] Node-only certificate %{name} renewed on node %{node}", map[string]any{
			"name": name,
			"node": nodeKey,
		}).ToString())
	}
	notification.Success("Renew Certificate Success", "Certificate %{name} renewed successfully", map[string]any{
		"name":     name,
		"node_key": nodeKey,
		"filename": record.Filename,
	})
}

// buildNodeOnlyNotificationDetails reuses the controller failure details and
// adds the node identity of the record.
func buildNodeOnlyNotificationDetails(name string, record nodeapi.Certificate, nodeKey string, err error) map[string]any {
	details := buildAutoRenewNotificationDetails(name, err)
	details["node_key"] = nodeKey
	details["filename"] = record.Filename
	return details
}

// nodeOnlyTarget returns the node id and node database key of one scan target.
func nodeOnlyTarget(node *model.Node) (uint64, string) {
	if node == nil || node.Kind != model.NodeKindRuntime {
		return 0, nodeseed.LocalNodeKey
	}
	return node.ID, nodeseed.NodeKey(node.ID)
}

// nodeOnlyCertificateName renders the operator-facing identity of a node-owned
// certificate. It always carries the node key and, when it differs from the
// domains or filename already used, the configuration filename.
func nodeOnlyCertificateName(record nodeapi.Certificate, nodeKey string) string {
	name := strings.Join(record.Domains, ", ")
	if name == "" {
		name = strings.TrimSpace(record.Filename)
	}
	if name == "" {
		name = strings.TrimSpace(record.UID)
	}
	if filename := strings.TrimSpace(record.Filename); filename != "" && filename != name {
		name = fmt.Sprintf("%s (%s)", name, filename)
	}
	return fmt.Sprintf("%s on node %s", name, nodeKey)
}

// nodeOnlyRecordIdentity returns a short identity for a log line.
func nodeOnlyRecordIdentity(record nodeapi.Certificate) string {
	if filename := strings.TrimSpace(record.Filename); filename != "" {
		return filename
	}
	if uid := strings.TrimSpace(record.UID); uid != "" {
		return uid
	}
	return fmt.Sprintf("legacy id %d", record.LegacyID)
}

// nodeOnlyPlan indexes the node renewal plan for lookups by record.
type nodeOnlyPlan struct {
	byUID      map[string]noderenewal.PlanEntry
	byLegacyID map[uint64]noderenewal.PlanEntry
}

// indexNodeOnlyPlan builds the lookup tables of one node plan.
func indexNodeOnlyPlan(entries []noderenewal.PlanEntry) nodeOnlyPlan {
	plan := nodeOnlyPlan{
		byUID:      make(map[string]noderenewal.PlanEntry, len(entries)),
		byLegacyID: make(map[uint64]noderenewal.PlanEntry, len(entries)),
	}
	for _, entry := range entries {
		if uid := strings.TrimSpace(entry.UID); uid != "" {
			plan.byUID[uid] = entry
		}
		if entry.LegacyID != nil && *entry.LegacyID != 0 {
			plan.byLegacyID[*entry.LegacyID] = entry
		}
	}
	return plan
}

// lookup finds the plan entry of one listed record. The uid is the portable
// identity; the legacy id is the fallback for a plan that reports it.
func (p nodeOnlyPlan) lookup(record nodeapi.Certificate) (noderenewal.PlanEntry, bool) {
	if uid := strings.TrimSpace(record.UID); uid != "" {
		if entry, ok := p.byUID[uid]; ok {
			return entry, true
		}
	}
	if record.LegacyID != 0 {
		if entry, ok := p.byLegacyID[record.LegacyID]; ok {
			return entry, true
		}
	}
	return noderenewal.PlanEntry{}, false
}
