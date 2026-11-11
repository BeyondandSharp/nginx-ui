package certnode

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

const (
	// DefaultRenewBeforeDays is the default renewal threshold, matching the
	// controller certificate setting.
	DefaultRenewBeforeDays = 30
	// MaxRenewBeforeDays is the largest accepted renewal threshold.
	MaxRenewBeforeDays = 90
)

// RenewalPlanOptions configures one renewal.plan action.
type RenewalPlanOptions struct {
	// Now is the evaluation time. Zero uses the node clock.
	Now time.Time
	// RenewBeforeDays is the remaining-validity threshold in days. Values below
	// one use DefaultRenewBeforeDays and values above MaxRenewBeforeDays are
	// clamped.
	RenewBeforeDays int
}

// normalized applies the defaults and clamps the threshold.
func (o RenewalPlanOptions) normalized() (time.Time, int) {
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	days := o.RenewBeforeDays
	if days < 1 {
		days = DefaultRenewBeforeDays
	}
	if days > MaxRenewBeforeDays {
		days = MaxRenewBeforeDays
	}
	return now.UTC(), days
}

// RenewalEntry is one certificate in a renewal plan.
type RenewalEntry struct {
	// UID is the external record identity.
	UID string `json:"uid"`
	// Filename is the nginx configuration filename.
	Filename string `json:"filename"`
	// Domains lists the certificate domains.
	Domains []string `json:"domains"`
	// AutoCert is the controller auto-cert state.
	AutoCert int `json:"auto_cert"`
	// NotAfter is the parsed certificate expiry, absent when the file is
	// missing or unreadable.
	NotAfter *time.Time `json:"not_after,omitempty"`
	// DaysLeft is the floored number of days until expiry, absent when the
	// certificate could not be read.
	DaysLeft *int `json:"days_left,omitempty"`
	// Due reports whether the certificate expires within the threshold.
	Due bool `json:"due"`
	// Reason explains a missing or unreadable file, or why the certificate is
	// due. An empty value means the certificate is present and not due.
	Reason string `json:"reason,omitempty"`
}

// RenewalPlan is the renewal.plan response.
type RenewalPlan struct {
	OK              bool           `json:"ok"`
	Path            string         `json:"path"`
	NodeKey         string         `json:"node_key"`
	Now             time.Time      `json:"now"`
	RenewBeforeDays int            `json:"renew_before_days"`
	Checked         int            `json:"checked"`
	DueCount        int            `json:"due_count"`
	MissingCount    int            `json:"missing_count"`
	Entries         []RenewalEntry `json:"entries"`
}

// RenewalPlan reads every certificate record, reads the recorded leaf
// certificate file when it is readable and computes the remaining validity. A
// missing or unreadable file is reported per entry with a reason; it never
// fails the whole plan.
func (n *Node) RenewalPlan(ctx context.Context, options RenewalPlanOptions) (RenewalPlan, error) {
	now, days := options.normalized()
	certs, err := n.listAll(ctx)
	if err != nil {
		return RenewalPlan{}, err
	}
	plan := RenewalPlan{
		OK:              true,
		Path:            n.Path(),
		NodeKey:         n.nodeKey,
		Now:             now,
		RenewBeforeDays: days,
		Checked:         len(certs),
		Entries:         make([]RenewalEntry, 0, len(certs)),
	}
	for _, cert := range certs {
		entry := RenewalEntry{
			UID:      cert.UID,
			Filename: cert.Filename,
			Domains:  nonNilStrings(cert.Domains),
			AutoCert: cert.AutoCert,
		}
		path := certificateFilePath(cert)
		if path == "" {
			entry.Reason = "certificate path is not recorded"
			plan.MissingCount++
			plan.Entries = append(plan.Entries, entry)
			continue
		}
		notAfter, err := certificateNotAfter(path)
		if err != nil {
			entry.Reason = err.Error()
			plan.MissingCount++
			plan.Entries = append(plan.Entries, entry)
			continue
		}
		remaining := int(math.Floor(notAfter.Sub(now).Hours() / 24))
		entry.NotAfter = &notAfter
		entry.DaysLeft = &remaining
		threshold := now.Add(time.Duration(days) * 24 * time.Hour)
		if !notAfter.After(threshold) {
			entry.Due = true
			entry.Reason = "certificate expires within the renewal threshold"
			plan.DueCount++
		}
		plan.Entries = append(plan.Entries, entry)
	}
	return plan, nil
}

// listAll returns every certificate record, following the shard page size.
func (n *Node) listAll(ctx context.Context) ([]certshard.Cert, error) {
	const pageSize = 500
	out := make([]certshard.Cert, 0)
	for offset := 0; ; offset += pageSize {
		page, err := n.store.List(ctx, certshard.ListOptions{
			OrderBy: certshard.OrderByUID,
			Limit:   pageSize,
			Offset:  offset,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < pageSize {
			return out, nil
		}
		// Defensive bound: 500 records per page times 100 pages covers a fleet
		// far larger than any single node is expected to own.
		if offset >= pageSize*99 {
			return out, nil
		}
	}
}

// certificateFilePath returns the leaf certificate path of a record. The
// recorded certificate file entry wins over the configured path.
func certificateFilePath(cert certshard.Cert) string {
	for _, file := range cert.Files {
		if file.Kind == certshard.FileKindCertificate && strings.TrimSpace(file.Path) != "" {
			return file.Path
		}
	}
	return strings.TrimSpace(cert.SSLCertificatePath)
}

// certificateNotAfter reads one PEM certificate file and returns its expiry.
func certificateNotAfter(path string) (time.Time, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, fmt.Errorf("certificate file is not readable: %w", err)
	}
	rest := data
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return time.Time{}, fmt.Errorf("certificate file cannot be parsed: %w", err)
		}
		return certificate.NotAfter.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("certificate file has no PEM certificate block")
}

// nonNilStrings replaces a nil string slice with an empty one.
func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// ParseRenewalPlanOptions decodes a renewal.plan parameter map.
func ParseRenewalPlanOptions(params map[string]any) (RenewalPlanOptions, error) {
	options := RenewalPlanOptions{}
	if params != nil {
		if raw, ok := params["now"]; ok && raw != nil {
			text, isText := raw.(string)
			if !isText {
				return RenewalPlanOptions{}, fmt.Errorf("params.now must be an RFC 3339 string")
			}
			text = strings.TrimSpace(text)
			if text != "" {
				parsed, err := time.Parse(time.RFC3339, text)
				if err != nil {
					return RenewalPlanOptions{}, fmt.Errorf("params.now must be an RFC 3339 string: %w", err)
				}
				options.Now = parsed
			}
		}
		days, err := intParam(params, "renew_before_days")
		if err != nil {
			return RenewalPlanOptions{}, err
		}
		options.RenewBeforeDays = days
	}
	return options, nil
}

// intParam reads an optional integer action parameter from a JSON number or a
// decimal string.
func intParam(params map[string]any, key string) (int, error) {
	raw, ok := params[key]
	if !ok || raw == nil {
		return 0, nil
	}
	switch value := raw.(type) {
	case float64:
		if value != math.Trunc(value) {
			return 0, fmt.Errorf("params.%s must be an integer", key)
		}
		return int(value), nil
	case int:
		return value, nil
	case int64:
		return int(value), nil
	case uint64:
		return int(value), nil
	case string:
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return 0, nil
		}
		var parsed int
		if _, err := fmt.Sscanf(trimmed, "%d", &parsed); err != nil {
			return 0, fmt.Errorf("params.%s must be an integer", key)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("params.%s must be an integer", key)
	}
}
