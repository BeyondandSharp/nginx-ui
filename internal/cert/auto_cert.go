package cert

import (
	"context"
	"crypto/x509"
	stderrors "errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/noderenewal"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/internal/translation"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/query"
	"github.com/0xJacky/Nginx-UI/settings"
	pkgerrors "github.com/pkg/errors"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
	"gorm.io/gorm"
)

const (
	autoRenewFailureRetryCooldown = 12 * time.Hour
	// autoRenewDispatchTimeout bounds one renewal.run dispatch. An ACME flow
	// includes challenge propagation and must not hold the singleton cron slot
	// forever.
	autoRenewDispatchTimeout = 15 * time.Minute
)

func AutoCert() {
	defer func() {
		if err := recover(); err != nil {
			buf := make([]byte, 1024)
			runtime.Stack(buf, false)
			logger.Errorf("%s\n%s", err, buf)
		}
	}()
	logger.Info("AutoCert Worker Started")
	autoCertList := model.GetAutoCertList()
	for _, certModel := range autoCertList {
		autoCert(certModel)
	}
	// The controller-row loop above stays authoritative for every seeded record
	// (ARI for short-lived certificates, otherwise the remaining-validity
	// threshold). The node-only pass renews the certificates that exist only in
	// a node database through the node-side threshold plan and skips every
	// record that still has a controller row.
	autoCertNodeOnlyPass()
	logger.Info("AutoCert Worker End")
}

// autoRenewDependencies are the seams of the controller-side due decision for a
// runtime node. autoCert never runs an ACME client: the seams only read the
// current leaf certificate so the controller can decide with ARI or the
// remaining-validity threshold. Tests replace them.
var autoRenewDependencies = struct {
	loadNode  func(id uint64) (*model.Node, error)
	newClient func(node *model.Node) (*agentclient.Client, error)
	certInfo  func(ctx context.Context, node *model.Node, client *agentclient.Client, certPath string) (*Info, *x509.Certificate, error)
}{
	loadNode: func(id uint64) (*model.Node, error) {
		n := query.Node
		return n.Where(n.ID.Eq(id)).First()
	},
	newClient: agentclient.New,
	certInfo:  NodeCertificate,
}

// autoRenewDispatch hands one due renewal to the certificate node module on the
// owning node. It is a seam so the cron can be tested without a module host.
var autoRenewDispatch = func(ctx context.Context, certModel *model.Cert, options noderenewal.Options) (noderenewal.Result, error) {
	return noderenewal.Renew(ctx, certModel, options)
}

func autoCert(certModel *model.Cert) {
	log := NewLogger()
	log.SetCertModel(certModel)
	defer log.Close()

	targetName := getAutoRenewTargetName(certModel)
	now := time.Now()

	if shouldSkipAutoCertByStatus(certModel) {
		logger.Infof("Skip auto cert for %s due to status %s", targetName, certModel.Status)
		return
	}

	if shouldSkipAutoRenew(certModel, now) {
		logger.Infof("Skip auto renew for %s until %s after previous failure", targetName,
			certModel.LastAutoRenewAt.Add(autoRenewFailureRetryCooldown).Format(time.DateTime))
		return
	}

	// Renewal executes on the owning node (decision D1B). The controller keeps
	// the due decision, then dispatches renewal.run through the certificate node
	// module. There is no controller ACME fallback.
	owningNode, client, err := autoRenewNode(certModel)
	if err != nil {
		handleAutoRenewRecordFailure(certModel, log, targetName, err)
		return
	}

	decision, err := autoRenewDue(certModel, owningNode, client, now)
	if err != nil {
		handleAutoRenewRecordFailure(certModel, log, targetName, err)
		return
	}
	if !decision.Due {
		return
	}

	log.Info(translation.C("[Nginx UI] Renewing certificate on node %{node} through the cert-store node module", map[string]any{
		"node": noderenewal.OwningNodeKey(certModel),
	}))

	ctx, cancel := context.WithTimeout(context.Background(), autoRenewDispatchTimeout)
	defer cancel()
	result, err := autoRenewDispatch(ctx, certModel, noderenewal.Options{
		Force:           true,
		RenewBeforeDays: settings.CertSettings.GetCertRenewalInterval(),
		Now:             now,
	})
	if err != nil {
		// The node ran the challenge. A local HTTP-01 failure is still worth the
		// post-failure route diagnosis; a runtime node owns that diagnosis.
		if owningNode == nil && isHTTP01ChallengeMethod(certModel.ChallengeMethod) {
			err = appendHTTP01ProbeSummary(err, certModel.Domains, certModel.Filename, log)
		}
		handleAutoRenewRecordFailure(certModel, log, targetName, err)
		return
	}

	updateAutoRenewRecordSuccess(certModel, now)
	logRenewedCertificate(log, certModel, result.NotAfter)
	notification.Success("Renew Certificate Success", "Certificate %{name} renewed successfully", map[string]any{
		"name": targetName,
	})

	if owningNode == nil {
		// The local node wrote the recorded files in place. Keep pushing them to
		// the configured sync targets, exactly as the local issuance path did.
		if err := SyncToRemoteServer(certModel); err != nil {
			notification.Error("Sync Certificate Error", err.Error(), nil)
		}
	} else {
		// The owning node renewed its own material. Replicas still receive the
		// renewed pair through the existing node export path until replication
		// becomes a node-to-node task; a replica failure never fails the
		// renewal that already succeeded on the origin node.
		replicaCtx, replicaCancel := context.WithTimeout(context.Background(), nodeIssueTimeout)
		syncRenewedNodeCertificate(replicaCtx, certModel, owningNode)
		replicaCancel()
	}
}

// logRenewedCertificate writes the renewal result to the certificate log.
func logRenewedCertificate(log *Logger, certModel *model.Cert, notAfter string) {
	if notAfter != "" {
		log.Info(translation.C("[Nginx UI] Certificate renewed on node %{node}, expires at %{not_after}", map[string]any{
			"node":      noderenewal.OwningNodeKey(certModel),
			"not_after": notAfter,
		}))
		return
	}
	log.Info(translation.C("[Nginx UI] Certificate renewed on node %{node}", map[string]any{
		"node": noderenewal.OwningNodeKey(certModel),
	}))
}

// autoRenewNode resolves the node that owns the certificate material. The local
// node is nil/nil, matching the nodemodule dispatch convention.
func autoRenewNode(certModel *model.Cert) (*model.Node, *agentclient.Client, error) {
	owningNodeID := noderenewal.OwningNodeID(certModel)
	if owningNodeID == 0 {
		return nil, nil, nil
	}
	node, err := autoRenewDependencies.loadNode(owningNodeID)
	if err != nil {
		return nil, nil, fmt.Errorf("load owning node %d: %w", owningNodeID, err)
	}
	if !node.Enabled {
		return nil, nil, fmt.Errorf("owning node %d is disabled", owningNodeID)
	}
	client, err := autoRenewDependencies.newClient(node)
	if err != nil {
		return nil, nil, fmt.Errorf("create agent client for node %d: %w", owningNodeID, err)
	}
	return node, client, nil
}

// autoRenewDecision is the controller due decision of one certificate.
type autoRenewDecision struct {
	Due            bool
	ReplacesCertID string
}

func autoRenewDue(certModel *model.Cert, node *model.Node, client *agentclient.Client, now time.Time) (autoRenewDecision, error) {
	if node != nil {
		return autoRenewDueOnNode(certModel, node, client, now)
	}
	return autoRenewDueLocally(certModel, now)
}

func autoRenewDueLocally(certModel *model.Cert, now time.Time) (autoRenewDecision, error) {
	if len(certModel.Filename) == 0 {
		return autoRenewDecision{}, ErrCertModelFilenameEmpty
	}
	if len(certModel.Domains) == 0 {
		return autoRenewDecision{}, pkgerrors.New("domains list is empty, try to reopen auto-cert for this config:" + certModel.Filename)
	}
	if certModel.SSLCertificatePath == "" {
		return autoRenewDecision{}, pkgerrors.New("ssl certificate path is empty, try to reopen auto-cert for this config:" + certModel.Filename)
	}
	certificate, err := getCertificate(certModel.SSLCertificatePath)
	if err != nil {
		return autoRenewDecision{}, pkgerrors.Wrap(err, "get certificate info error")
	}
	return decideAutoRenew(certModel, certificate, certificateInfo(certificate), now), nil
}

func autoRenewDueOnNode(certModel *model.Cert, node *model.Node, client *agentclient.Client, now time.Time) (autoRenewDecision, error) {
	if certModel.SSLCertificatePath == "" {
		return autoRenewDecision{}, pkgerrors.New("ssl certificate path is empty, try to reopen auto-cert for this config:" + certModel.Filename)
	}
	ctx, cancel := context.WithTimeout(context.Background(), nodeIssueTimeout)
	defer cancel()
	info, certificate, err := autoRenewDependencies.certInfo(ctx, node, client, certModel.SSLCertificatePath)
	if err != nil {
		return autoRenewDecision{}, fmt.Errorf("read certificate on node %d: %w", node.ID, err)
	}
	return decideAutoRenew(certModel, certificate, info, now), nil
}

// decideAutoRenew mirrors the previous due decision: an ARI schedule wins for
// short-lived certificates, otherwise the remaining-validity threshold applies.
func decideAutoRenew(certModel *model.Cert, certificate *x509.Certificate, info *Info, now time.Time) autoRenewDecision {
	scheduleDecision := getRenewalScheduleDecision(certModel, certificate, now)
	if scheduleDecision.UsesARI {
		return autoRenewDecision{Due: scheduleDecision.Due, ReplacesCertID: scheduleDecision.ReplacesCertID}
	}
	renewalThresholdDays := settings.CertSettings.GetCertRenewalInterval()
	return autoRenewDecision{
		Due:            shouldRenewACMECertificate(info, now, renewalThresholdDays),
		ReplacesCertID: scheduleDecision.ReplacesCertID,
	}
}

// newAutoRenewPayload deliberately leaves ConfigName empty, so IssueCert runs
// no pre-issuance route check for renewals: the check never blocks issuance
// anyway, and unattended renewals do not need its log. The route is probed
// only after a failed renewal, to explain the failure.
//
// It is kept for the transitional acme-node renewal path in node_issue.go; the
// D1B renewal dispatcher builds a scoped capability instead.
func newAutoRenewPayload(certModel *model.Cert, certInfo *Info, replacesCertID string) *ConfigPayload {
	return &ConfigPayload{
		CertID:                            certModel.ID,
		ServerName:                        certModel.Domains,
		ChallengeMethod:                   certModel.ChallengeMethod,
		Profile:                           certModel.Profile,
		DNSCredentialID:                   certModel.DnsCredentialID,
		KeyType:                           certModel.GetKeyType(),
		ACMEUserID:                        certModel.ACMEUserID,
		NotBefore:                         certInfo.NotBefore,
		MustStaple:                        certModel.MustStaple,
		LegoDisableCNAMESupport:           certModel.LegoDisableCNAMESupport,
		DisableAuthoritativeNSPropagation: certModel.DisableAuthoritativeNSPropagation,
		EnableCommonName:                  certModel.EnableCommonName,
		RevokeOld:                         certModel.RevokeOld,
		ReplacesCertID:                    replacesCertID,
	}
}

// appendHTTP01ProbeSummary probes the HTTP-01 route after a failed renewal
// (IssueCert has released the lock and the challenge port by then) and
// appends a short summary to the error, so the notification and the stored
// last renewal error say whether the challenge route itself is broken.
// The probe is best effort and never replaces the original error. Like
// every probe run, it discovers the endpoints of each domain from the
// effective configuration; configName (the certificate file name) is only a
// fallback source of listen addresses when nginx -T cannot be read.
func appendHTTP01ProbeSummary(err error, domains []string, configName string, log *Logger) error {
	if err == nil || len(domains) == 0 {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), http01ProbeOverallTimeout)
	defer cancel()

	var summary string
	// No reload happened just before this probe, so there is nothing to
	// wait for: a single round (plus the confirmation of a success) suffices.
	results, probeErr := autoRenewHTTP01Probe(ctx, domains,
		WithHTTP01ProbeConfigName(configName), WithHTTP01ProbeSettleTimeout(0))
	if probeErr != nil {
		summary = "not run: " + probeErr.Error()
	} else {
		summary = SummarizeHTTP01ProbeResults(results)
	}
	if log != nil {
		log.Info(translation.C("[Nginx UI] HTTP01 challenge route check after renewal failure: %{summary}", map[string]any{
			"summary": summary,
		}))
	}
	return fmt.Errorf("%w (HTTP-01 route check: %s)", err, summary)
}

// autoRenewHTTP01Probe is a test seam for the post-failure route probe.
var autoRenewHTTP01Probe = ProbeHTTP01Routes

func shouldRenewACMECertificate(info *Info, now time.Time, renewalThresholdDays int) bool {
	return shouldRenewCertificate(info, now, renewalThresholdDays)
}

func shouldSkipAutoRenew(certModel *model.Cert, now time.Time) bool {
	if certModel == nil || certModel.LastAutoRenewAt == nil || certModel.LastAutoRenewError == "" {
		return false
	}

	return now.Before(certModel.LastAutoRenewAt.Add(autoRenewFailureRetryCooldown))
}

// shouldSkipAutoCertByStatus returns true when an auto-renew attempt must not
// touch the certificate yet.
//
// A pending issuance is skipped: the operator has to finish it explicitly. A
// failure is skipped while it comes from an issuance outside the renewal cron
// (no auto-renew attempt recorded), so a broken manual issuance is not retried
// unattended. A failure recorded by the renewal cron itself is retried after
// the failure cooldown in shouldSkipAutoRenew.
func shouldSkipAutoCertByStatus(certModel *model.Cert) bool {
	if certModel == nil {
		return false
	}
	if certModel.Status == model.CertStatusPending {
		return true
	}
	return certModel.Status == model.CertStatusFailure && certModel.LastAutoRenewAt == nil
}

// handleAutoRenewFailure records a renewal failure for the paths that are not
// the node renewal dispatch, such as self-signed renewal. It only updates the
// auto-renew bookkeeping.
func handleAutoRenewFailure(certModel *model.Cert, log *Logger, name string, err error) {
	log.Error(err)
	updateAutoRenewStatus(certModel, time.Now(), err.Error())
	notification.Error("Renew Certificate Error", "Certificate %{name} renewal failed: %{error}",
		buildAutoRenewNotificationDetails(name, err))
}

// handleAutoRenewRecordFailure records a failed node renewal dispatch on the
// transitional controller certificate row and notifies the operator.
func handleAutoRenewRecordFailure(certModel *model.Cert, log *Logger, name string, err error) {
	log.Error(err)
	updateAutoRenewRecord(certModel, time.Now(), err, false)
	notification.Error("Renew Certificate Error", "Certificate %{name} renewal failed: %{error}",
		buildAutoRenewNotificationDetails(name, err))
}

func updateAutoRenewStatus(certModel *model.Cert, at time.Time, renewalError string) {
	if certModel == nil {
		return
	}

	certModel.LastAutoRenewAt = &at
	certModel.LastAutoRenewError = renewalError

	updateCertColumns(certModel.ID, func(stored *model.Cert) {
		stored.LastAutoRenewAt = &at
		stored.LastAutoRenewError = renewalError
	}, func(db *gorm.DB) error {
		return db.Model(&model.Cert{}).
			Where("id = ?", certModel.ID).
			Updates(map[string]any{
				"last_auto_renew_at":    at,
				"last_auto_renew_error": renewalError,
			}).Error
	})
}

// updateAutoRenewRecordSuccess records a successful node renewal and clears the
// cached ARI schedule of the previous certificate.
func updateAutoRenewRecordSuccess(certModel *model.Cert, at time.Time) {
	updateAutoRenewRecord(certModel, at, nil, true)
}

// updateAutoRenewRecord updates the transitional controller read-model row
// after a node renewal: the renewal bookkeeping, the last attempt, the status
// and the last error. The node owns the authoritative record and material; the
// controller row is kept in sync until the certificate surface moves.
func updateAutoRenewRecord(certModel *model.Cert, at time.Time, renewalErr error, success bool) {
	if certModel == nil {
		return
	}

	message := ""
	if renewalErr != nil {
		message = ShortError(renewalErr)
	}
	status := model.CertStatusSuccess
	if !success {
		status = model.CertStatusFailure
	}

	certModel.LastAutoRenewAt = &at
	certModel.LastAutoRenewError = message
	certModel.LastAttemptAt = &at
	certModel.Status = status
	certModel.LastError = message
	if success {
		certModel.NextAutoRenewAt = nil
		certModel.LastRenewalInfoCheckAt = nil
		certModel.AutoRenewScheduleFingerprint = ""
	}

	updateCertColumns(certModel.ID, func(stored *model.Cert) {
		stored.LastAutoRenewAt = &at
		stored.LastAutoRenewError = message
		stored.LastAttemptAt = &at
		stored.Status = status
		stored.LastError = message
		if success {
			stored.NextAutoRenewAt = nil
			stored.LastRenewalInfoCheckAt = nil
			stored.AutoRenewScheduleFingerprint = ""
		}
	}, func(db *gorm.DB) error {
		updates := map[string]any{
			"last_auto_renew_at":    at,
			"last_auto_renew_error": message,
			"last_attempt_at":       at,
			"status":                status,
			"last_error":            message,
		}
		if success {
			updates["next_auto_renew_at"] = nil
			updates["last_renewal_info_check_at"] = nil
			updates["auto_renew_schedule_fingerprint"] = ""
		}
		return db.Model(&model.Cert{}).Where("id = ?", certModel.ID).Updates(updates).Error
	})
}

func buildAutoRenewNotificationDetails(name string, err error) map[string]any {
	details := map[string]any{
		"name": name,
	}

	if err == nil {
		return details
	}

	details["error"] = strings.TrimSpace(err.Error())
	details["response"] = getAutoRenewNotificationResponse(err)

	return details
}

func getAutoRenewNotificationResponse(err error) any {
	if err == nil {
		return nil
	}

	var cosyErr *cosy.Error
	if stderrors.As(err, &cosyErr) {
		return cosyErr
	}

	return strings.TrimSpace(err.Error())
}

func getAutoRenewTargetName(certModel *model.Cert) string {
	if certModel == nil {
		return "unknown certificate"
	}

	if len(certModel.Domains) > 0 {
		return strings.Join(certModel.Domains, ", ")
	}

	if certModel.Filename != "" {
		return certModel.Filename
	}

	if certModel.Name != "" {
		return certModel.Name
	}

	if certModel.SelfSignedConfig != nil && len(certModel.SelfSignedConfig.IPAddresses) > 0 {
		return strings.Join(certModel.SelfSignedConfig.IPAddresses, ", ")
	}

	return "unknown certificate"
}
