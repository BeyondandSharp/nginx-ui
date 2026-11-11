package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/go-acme/lego/v5/certificate"
)

// testModuleRegistration is a controller-shaped ACME registration.
const testModuleRegistration = `{"body":{"status":"valid"},"uri":"https://acme.example/acct/1"}`

// fakeModuleRenewer is the renewal.run execution seam used by the protocol
// tests; it never contacts an ACME server.
type fakeModuleRenewer struct {
	calls   int
	request certnode.RenewRequest
	result  certificate.Resource
	err     error
}

// Renew implements certnode.Renewer.
func (f *fakeModuleRenewer) Renew(_ context.Context, request certnode.RenewRequest) (certificate.Resource, error) {
	f.calls++
	f.request = request
	if f.err != nil {
		return certificate.Resource{}, f.err
	}
	return f.result, nil
}

// newModuleAccountKeyPEM returns a fresh ACME account key.
func newModuleAccountKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate account key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal account key: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// newModuleCertificateKey returns a fresh certificate private key.
func newModuleCertificateKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate certificate key: %v", err)
	}
	return key
}

// moduleKeyPEM returns the PKCS#8 PEM of a certificate key.
func moduleKeyPEM(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal certificate key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

// moduleCertPEM returns a self-signed PEM certificate.
func moduleCertPEM(t *testing.T, key *ecdsa.PrivateKey, notBefore, notAfter time.Time, domains []string) []byte {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: domains[0]},
		DNSNames:     domains,
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// moduleCapability builds a valid capability parameter map.
func moduleCapability(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"ca_dir":           "https://acme.example/directory",
		"email":            "ops@example.com",
		"account_key_pem":  newModuleAccountKeyPEM(t),
		"registration":     testModuleRegistration,
		"challenge_method": "http01",
		"http_port":        "9180",
		"bundle":           true,
	}
}

// renewedCertificateNotAfter returns the leaf expiry of a PEM bundle.
func renewedCertificateNotAfter(t *testing.T, data []byte) time.Time {
	t.Helper()
	leaf, err := certcrypto.ParsePEMCertificate(data)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	return leaf.NotAfter.UTC()
}

func TestModuleRenewalRunAction(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	// The sealer key travels in the action parameters instead of the module
	// environment, which is the controller-scoped per-call capability path.
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")

	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	certificateDirectory := filepath.Join(t.TempDir(), "certs")
	certificatePath := filepath.Join(certificateDirectory, "fullchain.pem")
	keyPath := filepath.Join(certificateDirectory, "private.key")
	oldKey := newModuleCertificateKey(t)
	oldKeyPEM := moduleKeyPEM(t, oldKey)
	oldCertPEM := moduleCertPEM(t, oldKey, now.Add(-90*24*time.Hour), now.Add(10*24*time.Hour), []string{"renew.example.com"})

	record := sampleCertificate(testUIDA, "renew.example.com")
	record["domains"] = []string{"renew.example.com"}
	record["ssl_certificate_path"] = certificatePath
	record["ssl_certificate_key_path"] = keyPath
	record["legacy_id"] = float64(555)
	record["files"] = []map[string]any{
		{"kind": "certificate", "path": certificatePath},
		{"kind": "private_key", "path": keyPath},
	}
	record["material"] = map[string]any{
		"domain":      "renew.example.com",
		"private_key": oldKeyPEM,
		"certificate": oldCertPEM,
	}
	seed := seedParams(record)
	seed["sealer_key"] = testSealerKey

	newKey := newModuleCertificateKey(t)
	newNotAfter := now.Add(90 * 24 * time.Hour)
	newCertPEM := moduleCertPEM(t, newKey, now, newNotAfter, []string{"renew.example.com"})
	newKeyPEM := moduleKeyPEM(t, newKey)
	renewer := &fakeModuleRenewer{result: certificate.Resource{
		Domains:           []string{"renew.example.com"},
		KeyType:           certcrypto.EC256,
		CertURL:           "https://acme.example/cert/2",
		PrivateKey:        newKeyPEM,
		Certificate:       newCertPEM,
		IssuerCertificate: newCertPEM,
	}}
	originalRenewer := renewalRenewer
	renewalRenewer = renewer
	t.Cleanup(func() { renewalRenewer = originalRenewer })

	input := strings.Join([]string{
		moduleRequest(t, "certs.seed", seed),
		moduleRequest(t, "certs.get", map[string]any{"legacy_id": float64(555)}),
		moduleRequest(t, "renewal.run", map[string]any{
			"uid":        testUIDA,
			"legacy_id":  float64(555),
			"capability": moduleCapability(t),
			"options":    map[string]any{"force": true},
			"sealer_key": testSealerKey,
			"now":        now.Format(time.RFC3339),
		}),
		moduleRequest(t, "certs.get", map[string]any{"uid": testUIDA}),
		moduleRequest(t, "certs.list", map[string]any{"legacy_id": float64(555)}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 5 {
		t.Fatalf("got %d responses, want 5", len(responses))
	}
	requireModuleOK(t, responses[0])
	if responses[0]["created"] != float64(1) {
		t.Fatalf("seed = %v", responses[0])
	}
	requireModuleOK(t, responses[1])
	if responses[1]["certificate"].(map[string]any)["legacy_id"] != float64(555) {
		t.Fatalf("get did not return legacy_id: %v", responses[1])
	}

	requireModuleOK(t, responses[2])
	if responses[2]["renewed"] != true || responses[2]["uid"] != testUIDA {
		t.Fatalf("renewal response = %v", responses[2])
	}
	if responses[2]["legacy_id"] != float64(555) {
		t.Fatalf("renewal legacy_id = %v", responses[2]["legacy_id"])
	}
	notAfter, err := time.Parse(time.RFC3339, responses[2]["not_after"].(string))
	if err != nil {
		t.Fatalf("parse not_after: %v", err)
	}
	if !notAfter.Equal(newNotAfter) {
		t.Fatalf("not_after = %v, want %v", notAfter, newNotAfter)
	}
	rawResponse, err := json.Marshal(responses[2])
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	if bytes.Contains(rawResponse, []byte("PRIVATE KEY")) {
		t.Fatalf("renewal response leaks material: %s", rawResponse)
	}

	// The renewed files and updated record are visible through the node.
	keyData, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read renewed key: %v", err)
	}
	if !bytes.Equal(keyData, newKeyPEM) {
		t.Fatalf("renewed key file does not match the ACME result")
	}
	certificateData, err := os.ReadFile(certificatePath)
	if err != nil {
		t.Fatalf("read renewed certificate: %v", err)
	}
	if !bytes.Equal(certificateData, newCertPEM) {
		t.Fatalf("renewed certificate file does not match the ACME result")
	}
	if renewedCertificateNotAfter(t, certificateData).IsZero() {
		t.Fatalf("renewed certificate has no expiry")
	}

	requireModuleOK(t, responses[3])
	certificateResponse := responses[3]["certificate"].(map[string]any)
	if certificateResponse["legacy_id"] != float64(555) {
		t.Fatalf("renewed record lost legacy_id: %v", certificateResponse)
	}
	if certificateResponse["status"] != "success" {
		t.Fatalf("renewed record status = %v", certificateResponse["status"])
	}
	if certificateResponse["fingerprint"] == "" {
		t.Fatalf("renewed record has no fingerprint")
	}
	requireModuleOK(t, responses[4])
	if responses[4]["count"] != float64(1) {
		t.Fatalf("legacy_id list = %v", responses[4])
	}
	if renewer.calls != 1 {
		t.Fatalf("renewer calls = %d, want 1", renewer.calls)
	}
	if renewer.request.Resource.Certificate == nil || renewer.request.Resource.PrivateKey == nil {
		t.Fatalf("renewer did not receive the stored resource")
	}
}

func TestModuleRenewalRunErrors(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, testSealerKey)

	// A missing target record is a clear error.
	response := runModule(t, moduleRequest(t, "renewal.run", map[string]any{
		"uid":        testUIDA,
		"capability": moduleCapability(t),
	}))[0]
	requireModuleError(t, response, "not found")

	// A missing capability never reaches the ACME client.
	response = runModule(t, moduleRequest(t, "renewal.run", map[string]any{"uid": testUIDA}))[0]
	requireModuleError(t, response, "capability.account_key_pem is required")

	// A malformed now is rejected during parameter decoding.
	response = runModule(t, moduleRequest(t, "renewal.run", map[string]any{"now": "yesterday"}))[0]
	requireModuleError(t, response, "params.now")

	// A record without sealed material fails with a clear material error.
	seed := seedParams(sampleCertificate(testUIDA, "missing.example.com"))
	requireModuleOK(t, runModule(t, moduleRequest(t, "certs.seed", seed))[0])
	response = runModule(t, moduleRequest(t, "renewal.run", map[string]any{
		"uid":        testUIDA,
		"capability": moduleCapability(t),
		"options":    map[string]any{"force": true},
	}))[0]
	requireModuleError(t, response, "seed the material before renewal")
}

func TestModuleSeedLegacyIDVariants(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")

	topLevel := sampleCertificate(testUIDA, "a.example.com")
	topLevel["legacy_id"] = float64(11)
	payloadOnly := sampleCertificate("22222222-2222-4222-8222-222222222222", "b.example.com")
	payloadOnly["payload"] = map[string]any{"legacy_id": float64(22)}

	input := strings.Join([]string{
		moduleRequest(t, "certs.seed", seedParams(topLevel, payloadOnly)),
		moduleRequest(t, "certs.list", map[string]any{"legacy_id": float64(11)}),
		moduleRequest(t, "certs.get", map[string]any{"legacy_id": float64(22)}),
		moduleRequest(t, "certs.get", map[string]any{"filename": "a.example.com.conf"}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 4 {
		t.Fatalf("got %d responses, want 4", len(responses))
	}
	requireModuleOK(t, responses[0])
	requireModuleOK(t, responses[1])
	if responses[1]["count"] != float64(1) {
		t.Fatalf("list by legacy id = %v", responses[1])
	}
	requireModuleOK(t, responses[2])
	if responses[2]["certificate"].(map[string]any)["uid"] != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("get by payload legacy id = %v", responses[2])
	}
	requireModuleOK(t, responses[3])
	if responses[3]["certificate"].(map[string]any)["legacy_id"] != float64(11) {
		t.Fatalf("filename get legacy id = %v", responses[3])
	}
}
