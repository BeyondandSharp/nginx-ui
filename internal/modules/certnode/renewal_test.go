package certnode

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeTestCertificate writes a self-signed PEM certificate valid until
// notAfter and returns its path.
func writeTestCertificate(t *testing.T, path string, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		DNSNames:     []string{"example.com"},
		NotBefore:    notAfter.Add(-90 * 24 * time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	return path
}

// planEntry indexes a renewal plan by uid.
func planEntry(t *testing.T, plan RenewalPlan, uid string) RenewalEntry {
	t.Helper()
	for _, entry := range plan.Entries {
		if entry.UID == uid {
			return entry
		}
	}
	t.Fatalf("plan has no entry for %s", uid)
	return RenewalEntry{}
}

func TestRenewalPlanReportsDueNotDueAndUnreadableFiles(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	dir := t.TempDir()
	duePath := writeTestCertificate(t, filepath.Join(dir, "due.pem"), now.Add(5*24*time.Hour))
	notDuePath := writeTestCertificate(t, filepath.Join(dir, "not-due.pem"), now.Add(200*24*time.Hour))
	malformedPath := filepath.Join(dir, "malformed.pem")
	if err := os.WriteFile(malformedPath, []byte("not a certificate"), 0o600); err != nil {
		t.Fatalf("write malformed certificate: %v", err)
	}
	missingPath := filepath.Join(dir, "missing.pem")

	due := sampleSeedCert(testUIDA, "due.example.com")
	due.SSLCertificatePath = "/nonexistent/configured.pem"
	due.Files = []SeedFile{{Kind: "certificate", Path: duePath}}
	notDue := sampleSeedCert(testUIDB, "ok.example.com")
	notDue.Files = []SeedFile{{Kind: "certificate", Path: notDuePath}}
	missing := sampleSeedCert(testUIDC, "missing.example.com")
	missing.Files = []SeedFile{{Kind: "certificate", Path: missingPath}}
	malformed := sampleSeedCert("44444444-4444-4444-8444-444444444444", "malformed.example.com")
	malformed.Files = []SeedFile{{Kind: "certificate", Path: malformedPath}}
	noPath := sampleSeedCert("55555555-5555-4555-8555-555555555555", "no-path.example.com")
	noPath.Files = nil
	noPath.SSLCertificatePath = ""
	if _, err := node.Seed(context.Background(), SeedPayload{Certificates: []SeedCertificate{
		due, notDue, missing, malformed, noPath,
	}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}

	plan, err := node.RenewalPlan(context.Background(), RenewalPlanOptions{Now: now, RenewBeforeDays: 30})
	if err != nil {
		t.Fatalf("RenewalPlan: %v", err)
	}
	if !plan.OK || plan.Checked != 5 {
		t.Fatalf("plan = %+v, want checked 5", plan)
	}
	if plan.DueCount != 1 {
		t.Fatalf("due count = %d, want 1", plan.DueCount)
	}
	if plan.MissingCount != 3 {
		t.Fatalf("missing count = %d, want 3", plan.MissingCount)
	}

	dueEntry := planEntry(t, plan, testUIDA)
	if !dueEntry.Due || dueEntry.DaysLeft == nil || *dueEntry.DaysLeft != 5 {
		t.Fatalf("due entry = %+v, want due with 5 days left", dueEntry)
	}
	if dueEntry.NotAfter == nil || !dueEntry.NotAfter.Equal(now.Add(5*24*time.Hour)) {
		t.Fatalf("due entry not_after = %v", dueEntry.NotAfter)
	}
	if !strings.Contains(dueEntry.Reason, "renewal threshold") {
		t.Fatalf("due reason = %q", dueEntry.Reason)
	}

	notDueEntry := planEntry(t, plan, testUIDB)
	if notDueEntry.Due || notDueEntry.DaysLeft == nil || *notDueEntry.DaysLeft != 200 {
		t.Fatalf("not due entry = %+v, want not due with 200 days left", notDueEntry)
	}
	if notDueEntry.Reason != "" {
		t.Fatalf("not due reason = %q, want empty", notDueEntry.Reason)
	}

	missingEntry := planEntry(t, plan, testUIDC)
	if missingEntry.Due || missingEntry.NotAfter != nil {
		t.Fatalf("missing entry = %+v, want no expiry", missingEntry)
	}
	if !strings.Contains(missingEntry.Reason, "not readable") {
		t.Fatalf("missing reason = %q", missingEntry.Reason)
	}

	malformedEntry := planEntry(t, plan, "44444444-4444-4444-8444-444444444444")
	if malformedEntry.Due || !strings.Contains(malformedEntry.Reason, "no PEM certificate block") {
		t.Fatalf("malformed entry = %+v", malformedEntry)
	}

	noPathEntry := planEntry(t, plan, "55555555-5555-4555-8555-555555555555")
	if noPathEntry.Due || !strings.Contains(noPathEntry.Reason, "not recorded") {
		t.Fatalf("no path entry = %+v", noPathEntry)
	}
}

func TestRenewalPlanThresholdControlsDue(t *testing.T) {
	node, _ := openTestNode(t, "7", fixedSealer(t))
	now := testNow()
	path := writeTestCertificate(t, filepath.Join(t.TempDir(), "ok.pem"), now.Add(40*24*time.Hour))
	record := sampleSeedCert(testUIDA, "ok.example.com")
	record.Files = []SeedFile{{Kind: "certificate", Path: path}}
	if _, err := node.Seed(context.Background(), SeedPayload{Certificates: []SeedCertificate{record}}); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	plan, err := node.RenewalPlan(context.Background(), RenewalPlanOptions{Now: now, RenewBeforeDays: 30})
	if err != nil {
		t.Fatalf("RenewalPlan: %v", err)
	}
	if plan.Entries[0].Due {
		t.Fatalf("40 days left with a 30 day threshold is due")
	}
	plan, err = node.RenewalPlan(context.Background(), RenewalPlanOptions{Now: now, RenewBeforeDays: 90})
	if err != nil {
		t.Fatalf("RenewalPlan: %v", err)
	}
	if !plan.Entries[0].Due {
		t.Fatalf("40 days left with a 90 day threshold is not due")
	}
}

func TestParseRenewalPlanOptions(t *testing.T) {
	options, err := ParseRenewalPlanOptions(map[string]any{
		"now":               "2026-03-04T05:06:07Z",
		"renew_before_days": float64(45),
	})
	if err != nil {
		t.Fatalf("ParseRenewalPlanOptions: %v", err)
	}
	if !options.Now.Equal(testNow()) || options.RenewBeforeDays != 45 {
		t.Fatalf("options = %+v", options)
	}

	options, err = ParseRenewalPlanOptions(nil)
	if err != nil {
		t.Fatalf("ParseRenewalPlanOptions defaults: %v", err)
	}
	if options.RenewBeforeDays != 0 || !options.Now.IsZero() {
		t.Fatalf("default options = %+v", options)
	}
	now, days := options.normalized()
	if days != DefaultRenewBeforeDays {
		t.Fatalf("default days = %d, want %d", days, DefaultRenewBeforeDays)
	}
	if now.IsZero() {
		t.Fatalf("normalized now is zero")
	}
	now, days = RenewalPlanOptions{Now: testNow(), RenewBeforeDays: 500}.normalized()
	if days != MaxRenewBeforeDays || !now.Equal(testNow()) {
		t.Fatalf("clamped options = %v %d", now, days)
	}
	_, days = RenewalPlanOptions{RenewBeforeDays: -3}.normalized()
	if days != DefaultRenewBeforeDays {
		t.Fatalf("negative days = %d, want %d", days, DefaultRenewBeforeDays)
	}

	if _, err := ParseRenewalPlanOptions(map[string]any{"now": "yesterday"}); err == nil {
		t.Fatalf("invalid now did not fail")
	}
	if _, err := ParseRenewalPlanOptions(map[string]any{"renew_before_days": "many"}); err == nil {
		t.Fatalf("invalid threshold did not fail")
	}
	if _, err := ParseRenewalPlanOptions(map[string]any{"renew_before_days": 1.5}); err == nil {
		t.Fatalf("fractional threshold did not fail")
	}
}
