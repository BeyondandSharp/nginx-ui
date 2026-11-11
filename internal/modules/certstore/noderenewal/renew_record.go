package noderenewal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/go-acme/lego/v5/certcrypto"
)

// RenewRecord dispatches one renewal for a certificate record that exists only
// on the node.
//
// It deliberately skips the controller-row seeding and the D3 material
// migration of Renew: the record is owned by the node database and the
// controller holds no row for it. The record is addressed by uid, legacy id or
// filename, and the dispatch carries the sealing key derived for that node. A
// missing module, a missing record or missing material is reported as an error;
// the controller never falls back to a controller certificate row or a
// controller ACME call.
func RenewRecord(ctx context.Context, node *model.Node, client *agentclient.Client, record nodeapi.Certificate, options Options) (Result, error) {
	return defaultDispatcher.RenewRecord(ctx, node, client, record, options)
}

// RenewRecord dispatches one renewal for a node-owned certificate record.
func (d *Dispatcher) RenewRecord(ctx context.Context, node *model.Node, client *agentclient.Client, record nodeapi.Certificate, options Options) (Result, error) {
	if err := validateRenewalRecord(record); err != nil {
		return Result{}, err
	}
	nodeKey, err := d.activate(ctx, node, client)
	if err != nil {
		return Result{}, err
	}
	// The record must already exist on the node; renewal resolves it by uid,
	// legacy id or filename instead of seeding a controller row.
	capability, err := BuildCapability(renewalRecordCertificate(record, dispatchNodeID(node)))
	if err != nil {
		return Result{}, fmt.Errorf("build renewal capability for certificate %s on node %s: %w",
			recordLabel(record), nodeKey, err)
	}
	now := options.Now
	if now.IsZero() {
		now = d.now()
	}
	params, err := recordRenewalParams(nodeKey, record, capability, options, now)
	if err != nil {
		return Result{}, err
	}
	raw, err := d.run.Run(ctx, node, client, ModuleName, ActionRenewalRun, params)
	if err != nil {
		return Result{}, fmt.Errorf("renew certificate %s on node %s: %w", recordLabel(record), nodeKey, err)
	}
	if actionErr := nodeseed.ModuleActionError(raw); actionErr != nil {
		// A material-missing answer is reported as-is: a node-owned record has
		// to carry the material a renewal resumes, and only the node can seed
		// or migrate it. There is no controller fallback.
		return Result{}, fmt.Errorf("renew certificate %s on node %s: %w", recordLabel(record), nodeKey, actionErr)
	}
	var result Result
	if err := json.Unmarshal(raw, &result); err != nil {
		return Result{}, fmt.Errorf("decode renewal result of node %s: %w", nodeKey, err)
	}
	if err := validateRenewalResult(record, result); err != nil {
		return result, err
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

// validateRenewalRecord rejects a record the node module cannot address.
func validateRenewalRecord(record nodeapi.Certificate) error {
	if strings.TrimSpace(record.UID) != "" {
		return nil
	}
	if record.LegacyID != 0 {
		return nil
	}
	if strings.TrimSpace(record.Filename) != "" {
		return nil
	}
	return errors.New("node certificate record has no uid, legacy id or filename")
}

// recordRenewalParams renders the renewal.run action parameters of one
// node-owned record.
func recordRenewalParams(nodeKey string, record nodeapi.Certificate, capability Capability, options Options, now time.Time) (map[string]any, error) {
	params := map[string]any{
		"node_key":   nodeKey,
		"uid":        record.UID,
		"filename":   record.Filename,
		"capability": capability,
		"options": map[string]any{
			"force":             options.Force,
			"renew_before_days": options.RenewBeforeDays,
		},
	}
	if record.LegacyID > 0 {
		params["legacy_id"] = int64(record.LegacyID)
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

// validateRenewalResult rejects a renewal.run answer that names another record.
func validateRenewalResult(record nodeapi.Certificate, result Result) error {
	if uid := strings.TrimSpace(result.UID); uid != "" && strings.TrimSpace(record.UID) != "" && uid != record.UID {
		return fmt.Errorf("node renewed certificate %s instead of %s", uid, record.UID)
	}
	if result.LegacyID != 0 && record.LegacyID != 0 && result.LegacyID != record.LegacyID {
		return fmt.Errorf("node renewed legacy id %d instead of %d", result.LegacyID, record.LegacyID)
	}
	return nil
}

// renewalRecordCertificate builds the synthetic controller certificate shape
// the capability builder consumes. The shape only carries node record metadata:
// the controller row, its resource material and its ACME resource identifiers
// are never read for a node-owned record.
func renewalRecordCertificate(record nodeapi.Certificate, issueNodeID uint64) *model.Cert {
	return &model.Cert{
		Model:                             model.Model{ID: record.LegacyID},
		Name:                              record.Name,
		Domains:                           record.Domains,
		Filename:                          record.Filename,
		SSLCertificatePath:                record.SSLCertificatePath,
		SSLCertificateKeyPath:             record.SSLCertificateKeyPath,
		AutoCert:                          record.AutoCert,
		ChallengeMethod:                   record.ChallengeMethod,
		Profile:                           record.Profile,
		DnsCredentialID:                   record.DNSCredentialID,
		ACMEUserID:                        record.ACMEUserID,
		KeyType:                           certcrypto.KeyType(record.KeyType),
		SyncNodeIds:                       record.SyncNodeIDs,
		IssueNodeID:                       issueNodeID,
		MustStaple:                        record.MustStaple,
		LegoDisableCNAMESupport:           record.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: record.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  record.EnableCommonName,
		RevokeOld:                         record.RevokeOld,
	}
}

// dispatchNodeID returns the issue node id of a dispatch target: the runtime
// node id, or zero for the local full core.
func dispatchNodeID(node *model.Node) uint64 {
	if node == nil || node.Kind != model.NodeKindRuntime {
		return 0
	}
	return node.ID
}

// recordLabel renders a node record for an error message.
func recordLabel(record nodeapi.Certificate) string {
	if filename := strings.TrimSpace(record.Filename); filename != "" {
		return filename
	}
	if uid := strings.TrimSpace(record.UID); uid != "" {
		return uid
	}
	return fmt.Sprintf("legacy id %d", record.LegacyID)
}
