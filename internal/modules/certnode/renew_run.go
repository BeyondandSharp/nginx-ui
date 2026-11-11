package certnode

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// RenewalRunOptions controls one renewal.run action. The controller keeps the
// ARI and threshold decision; force lets it renew a certificate that the
// module safety net would otherwise consider not due.
type RenewalRunOptions struct {
	// Force renews even when the stored certificate is still outside the
	// renewal threshold.
	Force bool `json:"force,omitempty"`
	// RenewBeforeDays is the remaining-validity threshold used when Force is
	// false. Zero uses DefaultRenewBeforeDays and values above
	// MaxRenewBeforeDays are clamped.
	RenewBeforeDays int `json:"renew_before_days,omitempty"`
}

// RenewalRunParams is one renewal.run action payload. The capability is
// supplied per call and is never persisted.
type RenewalRunParams struct {
	// UID targets the record by its external identity. It wins over the other
	// lookup keys.
	UID string `json:"uid,omitempty"`
	// LegacyID targets the record by its transitional integer id.
	LegacyID *int64 `json:"legacy_id,omitempty"`
	// Filename targets the record by its configuration filename.
	Filename string `json:"filename,omitempty"`
	// Capability is the scoped ACME account, challenge and option bundle.
	Capability RenewalCapability `json:"capability"`
	// Options controls the due decision.
	Options RenewalRunOptions `json:"options,omitempty"`
	// Now is the RFC 3339 evaluation time. Empty uses the current time.
	Now string `json:"now,omitempty"`

	// now is the parsed evaluation time; it is not part of the wire contract.
	now time.Time
}

// RenewalRunReport is the renewal.run response. It carries metadata only; no
// certificate or private key bytes are ever returned.
type RenewalRunReport struct {
	// OK reports a successful action, also when the certificate was not due.
	OK bool `json:"ok"`
	// UID is the external record identity.
	UID string `json:"uid"`
	// LegacyID is the transitional integer id when the record carries one.
	LegacyID *int64 `json:"legacy_id,omitempty"`
	// Filename is the nginx configuration filename.
	Filename string `json:"filename"`
	// Domains lists the certificate domains.
	Domains []string `json:"domains"`
	// NotAfter is the current or renewed expiry.
	NotAfter *time.Time `json:"not_after,omitempty"`
	// Renewed reports whether an ACME renewal ran.
	Renewed bool `json:"renewed"`
	// Reason explains a not-due result or a renewal failure.
	Reason string `json:"reason,omitempty"`
}

// ParseRenewalRunParams decodes and validates a renewal.run parameter map.
// node_key and sealer_key are consumed when the node database is opened and are
// ignored here.
func ParseRenewalRunParams(params map[string]any) (RenewalRunParams, error) {
	var out RenewalRunParams
	if err := DecodeParams(params, &out); err != nil {
		return RenewalRunParams{}, err
	}
	if out.LegacyID != nil && *out.LegacyID < 0 {
		return RenewalRunParams{}, fmt.Errorf("params.legacy_id must not be negative")
	}
	if text := strings.TrimSpace(out.Now); text != "" {
		parsed, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return RenewalRunParams{}, fmt.Errorf("params.now must be an RFC 3339 string: %w", err)
		}
		out.now = parsed.UTC()
	}
	return out, nil
}

// RenewalRun executes one renewal.run action with the production lego renewer.
func (n *Node) RenewalRun(ctx context.Context, params RenewalRunParams) (RenewalRunReport, error) {
	return n.RenewalRunWith(ctx, params, nil)
}

// RenewalRunWith executes one renewal.run action. A nil renewer uses
// LegoRenewer; tests inject a fake renewer so no live ACME server is needed.
//
// The action loads the record and its sealed material, rebuilds the lego
// resource, renews, writes the renewed certificate and key atomically, seals
// the new material and updates the record metadata. A renewal failure also
// records status=failure and last_error on the node record.
func (n *Node) RenewalRunWith(ctx context.Context, params RenewalRunParams, renewer Renewer) (RenewalRunReport, error) {
	now := params.now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	capability, err := params.Capability.Normalize()
	if err != nil {
		return RenewalRunReport{}, err
	}
	cert, err := n.resolveRenewalTarget(ctx, params)
	if err != nil {
		return RenewalRunReport{}, err
	}
	legacy, err := LegacyID(cert)
	if err != nil {
		return RenewalRunReport{}, fmt.Errorf("certificate %s: %w", cert.UID, err)
	}
	material, err := n.store.GetMaterial(ctx, cert.UID)
	if err != nil {
		return RenewalRunReport{}, fmt.Errorf("read certificate material for %s: %w", cert.UID, err)
	}
	resource, err := buildRenewalResource(cert, material, capability)
	if err != nil {
		return RenewalRunReport{}, fmt.Errorf("certificate %s: %w", cert.UID, err)
	}
	notAfter, err := certificateNotAfterPEM(material.Certificate)
	if err != nil {
		return RenewalRunReport{}, fmt.Errorf("certificate %s: %w", cert.UID, err)
	}
	report := RenewalRunReport{
		OK:       true,
		UID:      cert.UID,
		LegacyID: legacy,
		Filename: cert.Filename,
		Domains:  nonNilStrings(resource.Domains),
		NotAfter: timePointer(notAfter),
	}
	if !params.Options.Force {
		days := normalizedRenewBeforeDays(params.Options.RenewBeforeDays)
		if !renewalDue(notAfter, now, days) {
			report.Renewed = false
			report.Reason = "certificate is not due for renewal"
			return report, nil
		}
	}
	if renewer == nil {
		renewer = LegoRenewer{}
	}
	renewed, err := renewer.Renew(ctx, RenewRequest{Capability: capability, Resource: resource})
	if err != nil {
		return RenewalRunReport{}, n.failRenewal(ctx, cert, now, err)
	}
	if len(renewed.PrivateKey) == 0 {
		return RenewalRunReport{}, n.failRenewal(ctx, cert, now, fmt.Errorf("renewed certificate has no private key"))
	}
	leaf, err := parseRenewedCertificate(renewed.Certificate)
	if err != nil {
		return RenewalRunReport{}, n.failRenewal(ctx, cert, now, err)
	}
	certificatePath := certificateFilePath(cert)
	keyPath := privateKeyFilePath(cert)
	if err := writeRenewedFiles(certificatePath, keyPath, renewed.Certificate, renewed.PrivateKey); err != nil {
		return RenewalRunReport{}, n.failRenewal(ctx, cert, now, err)
	}
	updated := cert
	updated.Fingerprint = certificateFingerprint(leaf)
	updated.Status = "success"
	updated.LastError = ""
	updated.LastAttemptAt = timePointer(now)
	updated.Files = updatedRenewedFiles(cert.Files, certificatePath, keyPath, renewed.Certificate, renewed.PrivateKey, now)
	updated.Payload = updatedRenewalPayload(cert.Payload, leaf.NotAfter, renewed, now)
	newMaterial := certshard.Material{
		Domain:            material.Domain,
		PrivateKey:        renewed.PrivateKey,
		Certificate:       renewed.Certificate,
		IssuerCertificate: renewed.IssuerCertificate,
		CSR:               renewed.CSR,
	}
	if _, err := n.store.Import(ctx, []certshard.ImportCert{{Cert: updated, Material: &newMaterial}}); err != nil {
		return RenewalRunReport{}, fmt.Errorf("store renewed certificate %s: %w", cert.UID, err)
	}
	report.Renewed = true
	report.NotAfter = timePointer(leaf.NotAfter.UTC())
	return report, nil
}

// resolveRenewalTarget selects the certificate record named by the action.
func (n *Node) resolveRenewalTarget(ctx context.Context, params RenewalRunParams) (certshard.Cert, error) {
	if uid := strings.TrimSpace(params.UID); uid != "" {
		return n.store.Get(ctx, uid)
	}
	if filename := strings.TrimSpace(params.Filename); filename != "" {
		uid, err := n.uidByFilename(ctx, filename)
		if err != nil {
			return certshard.Cert{}, err
		}
		return n.store.Get(ctx, uid)
	}
	if params.LegacyID != nil {
		view, err := n.getByLegacyID(ctx, *params.LegacyID)
		if err != nil {
			return certshard.Cert{}, err
		}
		return view.Cert, nil
	}
	return certshard.Cert{}, errors.New("params.uid, params.filename or params.legacy_id is required")
}

// failRenewal records the failure state on the node record and returns the
// original cause. The error text never contains private key bytes.
func (n *Node) failRenewal(ctx context.Context, cert certshard.Cert, now time.Time, cause error) error {
	cert.Status = "failure"
	cert.LastError = renewalErrorMessage(cause)
	cert.LastAttemptAt = timePointer(now)
	cert.Files = nil
	if _, err := n.store.Update(ctx, cert); err != nil {
		return fmt.Errorf("%w; update certificate %s renewal status: %v", cause, cert.UID, err)
	}
	return cause
}

// renewalErrorMessage bounds the error text stored on the record.
func renewalErrorMessage(err error) string {
	const maxLength = 2048
	message := strings.TrimSpace(err.Error())
	if len(message) > maxLength {
		message = message[:maxLength]
	}
	return message
}

// normalizedRenewBeforeDays applies the renewal threshold defaults.
func normalizedRenewBeforeDays(days int) int {
	if days < 1 {
		return DefaultRenewBeforeDays
	}
	if days > MaxRenewBeforeDays {
		return MaxRenewBeforeDays
	}
	return days
}

// renewalDue reports whether notAfter falls inside the renewal threshold.
func renewalDue(notAfter, now time.Time, days int) bool {
	threshold := now.Add(time.Duration(days) * 24 * time.Hour)
	return !notAfter.After(threshold)
}
