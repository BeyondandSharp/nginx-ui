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
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/nodedb"
	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// testNodeKey is the node key used by the protocol tests.
const testNodeKey = "7"

// testUIDA is a fixed external identity.
const testUIDA = "11111111-1111-4111-8111-111111111111"

// testSealerKey is a fixed 32-byte AES key in base64 form.
const testSealerKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

// moduleRequest encodes one protocol request line.
func moduleRequest(t *testing.T, action string, params map[string]any) string {
	t.Helper()
	payload := map[string]any{"action": action}
	if params != nil {
		payload["params"] = params
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	return string(data)
}

// runModule serves input through the JSON-lines protocol and decodes every
// response line.
func runModule(t *testing.T, input string) []map[string]any {
	t.Helper()
	var stdout bytes.Buffer
	if err := run(strings.NewReader(input), &stdout, os.Getenv); err != nil {
		t.Fatalf("module run failed: %v", err)
	}
	decoder := json.NewDecoder(&stdout)
	responses := make([]map[string]any, 0)
	for {
		var response map[string]any
		err := decoder.Decode(&response)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode response: %v\n%s", err, stdout.String())
		}
		responses = append(responses, response)
	}
	return responses
}

// requireModuleOK asserts a successful response.
func requireModuleOK(t *testing.T, response map[string]any) {
	t.Helper()
	if response["ok"] != true {
		t.Fatalf("response is not ok: %v", response)
	}
}

// requireModuleError asserts a failed response whose error contains want.
func requireModuleError(t *testing.T, response map[string]any, want string) {
	t.Helper()
	if response["ok"] != false {
		t.Fatalf("response ok = %v, want false: %v", response["ok"], response)
	}
	message, _ := response["error"].(string)
	if !strings.Contains(message, want) {
		t.Fatalf("error = %q, want it to contain %q", message, want)
	}
}

// setModuleEnv installs a clean module environment for one test.
func setModuleEnv(t *testing.T, root, nodeKey, keyMaterial string) {
	t.Helper()
	t.Setenv(certnode.EnvNodeDBRoot, root)
	t.Setenv(certnode.EnvNodeKey, nodeKey)
	t.Setenv(certnode.EnvNodeDBKey, keyMaterial)
	t.Setenv(envWorker, "")
}

// countValue reads one count from a status response.
func countValue(t *testing.T, response map[string]any, name string) float64 {
	t.Helper()
	counts, ok := response["counts"].(map[string]any)
	if !ok {
		t.Fatalf("status has no counts: %v", response)
	}
	value, ok := counts[name].(float64)
	if !ok {
		t.Fatalf("status count %q is missing: %v", name, counts)
	}
	return value
}

// seedParams builds a certs.seed payload.
func seedParams(certificates ...map[string]any) map[string]any {
	return map[string]any{"node_key": testNodeKey, "certificates": certificates}
}

// sampleCertificate returns a metadata-only seed certificate.
func sampleCertificate(uid, filename string) map[string]any {
	return map[string]any{
		"uid":                      uid,
		"name":                     filename,
		"filename":                 filename + ".conf",
		"ssl_certificate_path":     "/etc/nginx/ssl/" + filename + ".pem",
		"ssl_certificate_key_path": "/etc/nginx/ssl/" + filename + ".key",
		"domains":                  []string{filename + ".example.com"},
		"auto_cert":                1,
		"issue_node_id":            7,
		"status":                   "success",
		"files": []map[string]any{
			{"kind": "certificate", "path": "/etc/nginx/ssl/" + filename + ".pem", "sha256": "abc", "size": 10},
			{"kind": "private_key", "path": "/etc/nginx/ssl/" + filename + ".key", "sha256": "def", "size": 20},
		},
	}
}

func TestModuleMissingEnvironment(t *testing.T) {
	setModuleEnv(t, "", "", "")
	responses := runModule(t, moduleRequest(t, "certs.status", nil))
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], certnode.EnvNodeDBRoot)

	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, "not-a-node", "")
	responses = runModule(t, moduleRequest(t, "certs.status", nil))
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], "invalid node key")

	setModuleEnv(t, root, testNodeKey, "short")
	responses = runModule(t, moduleRequest(t, "certs.status", nil))
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], certnode.EnvNodeDBKey)
}

func TestModuleSeedListGetDeleteStatus(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")

	input := strings.Join([]string{
		moduleRequest(t, "certs.status", nil),
		moduleRequest(t, "certs.seed", seedParams(
			sampleCertificate(testUIDA, "a.example.com"),
			sampleCertificate("22222222-2222-4222-8222-222222222222", "b.example.com"),
		)),
		moduleRequest(t, "certs.seed", seedParams(
			sampleCertificate(testUIDA, "a.example.com"),
			sampleCertificate("22222222-2222-4222-8222-222222222222", "b.example.com"),
		)),
		moduleRequest(t, "certs.list", map[string]any{"status": "success"}),
		moduleRequest(t, "certs.get", map[string]any{"uid": testUIDA}),
		moduleRequest(t, "certs.delete", map[string]any{"uid": testUIDA}),
		moduleRequest(t, "certs.status", nil),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 7 {
		t.Fatalf("got %d responses, want 7", len(responses))
	}
	requireModuleOK(t, responses[0])
	if got := countValue(t, responses[0], "certificates"); got != 0 {
		t.Fatalf("initial certificates = %v, want 0", got)
	}
	requireModuleOK(t, responses[1])
	if responses[1]["created"] != float64(2) {
		t.Fatalf("first seed = %v, want created 2", responses[1])
	}
	requireModuleOK(t, responses[2])
	if responses[2]["skipped"] != float64(2) || responses[2]["created"] != float64(0) {
		t.Fatalf("second seed = %v, want skipped 2", responses[2])
	}
	requireModuleOK(t, responses[3])
	if responses[3]["count"] != float64(2) {
		t.Fatalf("list = %v, want count 2", responses[3])
	}
	requireModuleOK(t, responses[4])
	if _, ok := responses[4]["certificate"].(map[string]any); !ok {
		t.Fatalf("get response = %v, want a certificate", responses[4])
	}
	requireModuleOK(t, responses[5])
	if responses[5]["uid"] != testUIDA {
		t.Fatalf("delete uid = %v, want %s", responses[5]["uid"], testUIDA)
	}
	requireModuleOK(t, responses[6])
	if got := countValue(t, responses[6], "certificates"); got != 1 {
		t.Fatalf("final certificates = %v, want 1", got)
	}
	if responses[6]["integrity"] != "ok" {
		t.Fatalf("status integrity = %v, want ok", responses[6]["integrity"])
	}
	if responses[6]["schema_version"] != float64(2) {
		t.Fatalf("schema version = %v, want 2", responses[6]["schema_version"])
	}
}

func TestModuleOneShotServesOneRequest(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	input := moduleRequest(t, "certs.status", nil) + "\n" + moduleRequest(t, "certs.status", nil) + "\n"
	responses := runModule(t, input)
	if len(responses) != 1 {
		t.Fatalf("one-shot mode returned %d responses, want 1", len(responses))
	}
	requireModuleOK(t, responses[0])
	dbPath := filepath.Join(root, testNodeKey, "node.db")
	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat database: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("database mode = %04o, want 0600", mode)
	}
}

func TestModuleWorkerModeKeepsServing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")

	input := "not-json\n" +
		moduleRequest(t, "certs.status", nil) + "\n" +
		moduleRequest(t, "certs.unknown", nil) + "\n" +
		moduleRequest(t, "certs.seed", map[string]any{"certificates": []any{}}) + "\n"
	responses := runModule(t, input)
	if len(responses) != 4 {
		t.Fatalf("worker mode returned %d responses, want 4", len(responses))
	}
	requireModuleError(t, responses[0], "invalid request")
	requireModuleOK(t, responses[1])
	requireModuleError(t, responses[2], "unsupported action")
	requireModuleOK(t, responses[3])
	if responses[3]["created"] != float64(0) {
		t.Fatalf("empty seed = %v, want created 0", responses[3])
	}
}

func TestModuleSeedMaterialWithParamKey(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")
	const secret = "SUPER-SECRET-PROTOCOL-KEY"
	certificate := sampleCertificate(testUIDA, "a.example.com")
	certificate["material"] = map[string]any{
		"domain":      "a.example.com",
		"private_key": []byte("-----BEGIN PRIVATE KEY-----\n" + secret + "\n-----END PRIVATE KEY-----\n"),
		"certificate": []byte("-----BEGIN CERTIFICATE-----\nCERT\n-----END CERTIFICATE-----\n"),
	}
	params := seedParams(certificate)
	params["sealer_key"] = testSealerKey

	input := strings.Join([]string{
		moduleRequest(t, "certs.seed", params),
		moduleRequest(t, "certs.list", map[string]any{"uid": testUIDA}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	requireModuleOK(t, responses[0])
	if responses[0]["created"] != float64(1) {
		t.Fatalf("seed = %v, want created 1", responses[0])
	}
	requireModuleOK(t, responses[1])
	rawList, err := json.Marshal(responses[1])
	if err != nil {
		t.Fatalf("marshal list response: %v", err)
	}
	if strings.Contains(string(rawList), secret) {
		t.Fatalf("list response leaks material: %s", rawList)
	}

	// The material is encrypted at rest and readable with the same key.
	sealerKey, err := certnode.DecodeSealerKey(testSealerKey)
	if err != nil {
		t.Fatalf("DecodeSealerKey: %v", err)
	}
	sealer, err := nodedb.NewAESSealer(sealerKey)
	if err != nil {
		t.Fatalf("NewAESSealer: %v", err)
	}
	node, err := certnode.Open(context.Background(), certnode.Config{Root: root, NodeKey: testNodeKey, Sealer: sealer})
	if err != nil {
		t.Fatalf("open node: %v", err)
	}
	defer node.Close()
	material, err := node.Store().GetMaterial(context.Background(), testUIDA)
	if err != nil {
		t.Fatalf("GetMaterial: %v", err)
	}
	if !strings.Contains(string(material.PrivateKey), secret) {
		t.Fatalf("material did not round trip")
	}
	dbBytes, err := os.ReadFile(node.Path())
	if err != nil {
		t.Fatalf("read database: %v", err)
	}
	if strings.Contains(string(dbBytes), secret) {
		t.Fatalf("plaintext material found in the database file")
	}
}

func TestModuleSeedMaterialWithoutSealerFails(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	certificate := sampleCertificate(testUIDA, "a.example.com")
	certificate["material"] = map[string]any{"private_key": []byte("-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n")}
	responses := runModule(t, moduleRequest(t, "certs.seed", seedParams(certificate)))
	if len(responses) != 1 {
		t.Fatalf("got %d responses, want 1", len(responses))
	}
	requireModuleError(t, responses[0], "sealing key")
}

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
		Subject:      pkix.Name{CommonName: "renew.example.com"},
		DNSNames:     []string{"renew.example.com"},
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

func TestModuleRenewalPlan(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	duePath := writeTestCertificate(t, filepath.Join(t.TempDir(), "due.pem"), now.Add(5*24*time.Hour))
	due := sampleCertificate(testUIDA, "a.example.com")
	due["files"] = []map[string]any{{"kind": "certificate", "path": duePath}}
	missing := sampleCertificate("22222222-2222-4222-8222-222222222222", "b.example.com")
	missing["files"] = []map[string]any{{"kind": "certificate", "path": filepath.Join(t.TempDir(), "missing.pem")}}

	input := moduleRequest(t, "certs.seed", seedParams(due, missing)) + "\n" +
		moduleRequest(t, "renewal.plan", map[string]any{
			"now":               now.Format(time.RFC3339),
			"renew_before_days": 30,
		})
	responses := runModule(t, input)
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	requireModuleOK(t, responses[0])
	requireModuleOK(t, responses[1])
	if responses[1]["checked"] != float64(2) {
		t.Fatalf("checked = %v, want 2", responses[1]["checked"])
	}
	if responses[1]["due_count"] != float64(1) {
		t.Fatalf("due_count = %v, want 1", responses[1]["due_count"])
	}
	if responses[1]["missing_count"] != float64(1) {
		t.Fatalf("missing_count = %v, want 1", responses[1]["missing_count"])
	}
	entries, ok := responses[1]["entries"].([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("entries = %v", responses[1]["entries"])
	}
}

func TestModuleGetByPath(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	ctx := context.Background()
	const (
		sharedPath = "/etc/nginx/ssl/shared/fullchain.cer"
		testUIDB   = "22222222-2222-4222-8222-222222222222"
	)

	older := sampleCertificate(testUIDA, "a.example.com")
	older["ssl_certificate_path"] = sharedPath
	older["legacy_id"] = 11
	newest := sampleCertificate(testUIDB, "b.example.com")
	newest["ssl_certificate_path"] = sharedPath
	newest["legacy_id"] = 12

	requireModuleOK(t, runModule(t, moduleRequest(t, "certs.seed", seedParams(older, newest)))[0])

	// Make the second record the newest one for the shared path.
	node, err := certnode.Open(ctx, certnode.Config{Root: root, NodeKey: testNodeKey})
	if err != nil {
		t.Fatalf("open node: %v", err)
	}
	defer node.Close()
	for _, update := range []struct {
		uid       string
		updatedAt string
	}{
		{uid: testUIDA, updatedAt: "2026-01-01T00:00:00Z"},
		{uid: testUIDB, updatedAt: "2026-02-01T00:00:00Z"},
	} {
		if _, err := node.Store().DB().SQL().ExecContext(ctx,
			"UPDATE certificates SET updated_at = ? WHERE uid = ?", update.updatedAt, update.uid); err != nil {
			t.Fatalf("update record %s: %v", update.uid, err)
		}
	}

	response := runModule(t, moduleRequest(t, "certs.get_by_path", map[string]any{
		"node_key": testNodeKey,
		"path":     sharedPath,
	}))[0]
	requireModuleOK(t, response)
	certificate, ok := response["certificate"].(map[string]any)
	if !ok {
		t.Fatalf("get_by_path response = %v, want a certificate", response)
	}
	if certificate["uid"] != testUIDB {
		t.Fatalf("get_by_path uid = %v, want the newest record %s", certificate["uid"], testUIDB)
	}
	if certificate["ssl_certificate_path"] != sharedPath {
		t.Fatalf("get_by_path ssl_certificate_path = %v, want %s", certificate["ssl_certificate_path"], sharedPath)
	}
	if certificate["legacy_id"] != float64(12) {
		t.Fatalf("get_by_path legacy_id = %v, want 12", certificate["legacy_id"])
	}

	// A missing path is a coded not-found so the controller can fall back.
	missing := runModule(t, moduleRequest(t, "certs.get_by_path", map[string]any{
		"path": "/etc/nginx/ssl/missing/fullchain.cer",
	}))[0]
	requireModuleError(t, missing, "not found")
	if missing["code"] != certnode.CodeCertificateNotFound {
		t.Fatalf("missing path code = %v, want %s", missing["code"], certnode.CodeCertificateNotFound)
	}

	requireModuleError(t, runModule(t, moduleRequest(t, "certs.get_by_path", map[string]any{}))[0], "params.path")
}

// writeTestExportPair writes a self-signed certificate and its PKCS#8 private
// key into a temporary directory and returns their paths and contents.
func writeTestExportPair(t *testing.T) (string, string, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "export.example.com"},
		DNSNames:     []string{"export.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	dir := t.TempDir()
	certPath := filepath.Join(dir, "export.pem")
	keyPath := filepath.Join(dir, "export.key")
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath, certPEM, keyPEM
}

// TestModuleExport proves certs.export returns the PEM files recorded on the
// node and reports a missing file instead of falling back to sealed material.
func TestModuleExport(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")
	certPath, keyPath, certPEM, keyPEM := writeTestExportPair(t)

	record := sampleCertificate(testUIDA, "a.example.com")
	record["ssl_certificate_path"] = certPath
	record["ssl_certificate_key_path"] = keyPath
	record["legacy_id"] = 41
	missing := sampleCertificate("22222222-2222-4222-8222-222222222222", "b.example.com")
	missing["legacy_id"] = 42
	missing["ssl_certificate_path"] = filepath.Join(t.TempDir(), "missing.pem")
	missing["ssl_certificate_key_path"] = filepath.Join(t.TempDir(), "missing.key")

	input := strings.Join([]string{
		moduleRequest(t, "certs.seed", seedParams(record, missing)),
		moduleRequest(t, "certs.export", map[string]any{"legacy_id": 41, "include_key": true}),
		moduleRequest(t, "certs.export", map[string]any{"uid": testUIDA}),
		moduleRequest(t, "certs.export", map[string]any{"legacy_id": 42, "include_key": true}),
		moduleRequest(t, "certs.export", map[string]any{"legacy_id": 999}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 5 {
		t.Fatalf("got %d responses, want 5", len(responses))
	}
	requireModuleOK(t, responses[0])
	requireModuleOK(t, responses[1])
	if responses[1]["uid"] != testUIDA {
		t.Fatalf("export uid = %v, want %s", responses[1]["uid"], testUIDA)
	}
	if responses[1]["certificate_pem"] != string(certPEM) {
		t.Fatalf("export certificate PEM does not match the recorded file")
	}
	if responses[1]["key_pem"] != string(keyPEM) {
		t.Fatalf("export key PEM does not match the recorded file")
	}
	requireModuleOK(t, responses[2])
	if _, ok := responses[2]["key_pem"]; ok {
		t.Fatalf("certificate-only export returned a key: %v", responses[2])
	}
	requireModuleError(t, responses[3], "read recorded")
	requireModuleError(t, responses[4], "not found")
}

func TestModuleProtocolErrors(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	requireModuleError(t, runModule(t, moduleRequest(t, "certs.unknown", nil))[0], "unsupported action")
	requireModuleError(t, runModule(t, "{not json}")[0], "invalid request")
	requireModuleError(t, runModule(t, moduleRequest(t, "certs.get", map[string]any{}))[0], "params.uid")
	requireModuleError(t, runModule(t, moduleRequest(t, "renewal.plan", map[string]any{"now": "yesterday"}))[0], "params.now")
}

func TestModuleMaterialStatus(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, testSealerKey)
	t.Setenv(envWorker, "1")
	metadata := sampleCertificate(testUIDA, "a.example.com")
	withMaterial := sampleCertificate("22222222-2222-4222-8222-222222222222", "b.example.com")
	withMaterial["material"] = map[string]any{
		"domain": "b.example.com",
		"private_key": []byte(`-----BEGIN PRIVATE KEY-----
SECRET
-----END PRIVATE KEY-----
`),
		"certificate": []byte(`-----BEGIN CERTIFICATE-----
CERT
-----END CERTIFICATE-----
`),
	}
	input := strings.Join([]string{
		moduleRequest(t, "certs.seed", seedParams(metadata, withMaterial)),
		moduleRequest(t, "certs.material_status", map[string]any{"uid": testUIDA}),
		moduleRequest(t, "certs.material_status", map[string]any{"uid": "22222222-2222-4222-8222-222222222222"}),
		moduleRequest(t, "certs.material_status", map[string]any{"uid": "33333333-3333-4333-8333-333333333333"}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 4 {
		t.Fatalf("got %d responses, want 4", len(responses))
	}
	requireModuleOK(t, responses[0])
	requireModuleOK(t, responses[1])
	if responses[1]["status"].(map[string]any)["has_material"] != false {
		t.Fatalf("metadata record material status = %v, want false", responses[1])
	}
	requireModuleOK(t, responses[2])
	if responses[2]["status"].(map[string]any)["has_material"] != true {
		t.Fatalf("sealed record material status = %v, want true", responses[2])
	}
	requireModuleError(t, responses[3], "not found")
}

// TestModuleDeleteFiles proves certs.delete removes the recorded files only
// with delete_files and allowed_roots, keeps the old record-only default, and
// reports the stable not-found code.
func TestModuleDeleteFiles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")

	dir := t.TempDir()
	certPath := filepath.Join(dir, "delete.pem")
	keyPath := filepath.Join(dir, "delete.key")
	if err := os.WriteFile(certPath, []byte("CERT"), 0o644); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, []byte("KEY"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	record := sampleCertificate(testUIDA, "a.example.com")
	record["ssl_certificate_path"] = certPath
	record["ssl_certificate_key_path"] = keyPath
	record["legacy_id"] = 71

	input := strings.Join([]string{
		moduleRequest(t, "certs.seed", seedParams(record)),
		moduleRequest(t, "certs.delete", map[string]any{
			"legacy_id":     71,
			"delete_files":  true,
			"allowed_roots": []string{dir},
		}),
		moduleRequest(t, "certs.delete", map[string]any{"uid": testUIDA}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 3 {
		t.Fatalf("got %d responses, want 3", len(responses))
	}
	requireModuleOK(t, responses[0])
	requireModuleOK(t, responses[1])
	if responses[1]["uid"] != testUIDA {
		t.Fatalf("delete uid = %v, want %s", responses[1]["uid"], testUIDA)
	}
	deletedFiles, ok := responses[1]["deleted_files"].([]any)
	if !ok || len(deletedFiles) != 2 {
		t.Fatalf("deleted_files = %v, want the certificate and the key", responses[1]["deleted_files"])
	}
	for _, path := range []string{certPath, keyPath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("recorded file %s was not removed (err = %v)", path, err)
		}
	}
	// The second delete addresses the already removed record, so the module
	// answers with the stable not-found code.
	requireModuleError(t, responses[2], "not found")
	if responses[2]["code"] != certnode.CodeCertificateNotFound {
		t.Fatalf("missing record code = %v, want %s", responses[2]["code"], certnode.CodeCertificateNotFound)
	}
}

// TestModuleDeleteWithoutAllowedRootsKeepsFiles keeps the record-only default:
// delete_files is not sent, so the module never touches a recorded path.
func TestModuleDeleteWithoutAllowedRootsKeepsFiles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")

	dir := t.TempDir()
	certPath := filepath.Join(dir, "keep.pem")
	if err := os.WriteFile(certPath, []byte("CERT"), 0o644); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	record := sampleCertificate(testUIDA, "a.example.com")
	record["ssl_certificate_path"] = certPath

	input := moduleRequest(t, "certs.seed", seedParams(record)) + "\n" +
		moduleRequest(t, "certs.delete", map[string]any{"uid": testUIDA})
	responses := runModule(t, input)
	if len(responses) != 2 {
		t.Fatalf("got %d responses, want 2", len(responses))
	}
	requireModuleOK(t, responses[0])
	requireModuleOK(t, responses[1])
	if files, ok := responses[1]["deleted_files"].([]any); !ok || len(files) != 0 {
		t.Fatalf("deleted_files = %v, want none", responses[1]["deleted_files"])
	}
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("recorded file was removed by a record-only delete: %v", err)
	}
}

// createRecordParams builds one certs.create/certs.update record object.
func createRecordParams(certificatePath, keyPath string) map[string]any {
	return map[string]any{
		"name":                     "create.example.com",
		"filename":                 "create.example.com.conf",
		"ssl_certificate_path":     certificatePath,
		"ssl_certificate_key_path": keyPath,
		"domains":                  []string{"create.example.com"},
		"auto_cert":                1,
		"challenge_method":         "http01",
		"profile":                  "shortlived",
		"key_type":                 "P256",
		"issue_node_id":            7,
		"sync_node_ids":            []uint64{7},
	}
}

// createParams wraps a record into the certs.create parameter map.
func createParams(record map[string]any) map[string]any {
	return map[string]any{"node_key": testNodeKey, "record": record}
}

// writePairParams adds the PEM pair and allowed roots to a create/update map.
func writePairParams(params map[string]any, certificatePEM, keyPEM []byte, roots ...string) map[string]any {
	params["certificate_pem"] = string(certificatePEM)
	params["key_pem"] = string(keyPEM)
	params["allowed_roots"] = roots
	return params
}

// moduleCertificate returns the certificate object of an action response.
func moduleCertificate(t *testing.T, response map[string]any) map[string]any {
	t.Helper()
	requireModuleOK(t, response)
	certificate, ok := response["certificate"].(map[string]any)
	if !ok {
		t.Fatalf("response has no certificate: %v", response)
	}
	return certificate
}

// TestModuleCreateAndUpdate proves the certs.create and certs.update protocol
// actions: generated identity and legacy id, atomic file writes, metadata and
// file updates, and the stable not-found code. The responses never carry the
// certificate or key bytes.
func TestModuleCreateAndUpdate(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")
	_, _, certificatePEM, keyPEM := writeTestExportPair(t)

	dir := t.TempDir()
	firstCertificatePath := filepath.Join(dir, "first.pem")
	firstKeyPath := filepath.Join(dir, "first.key")
	secondCertificatePath := filepath.Join(dir, "second.pem")
	secondKeyPath := filepath.Join(dir, "second.key")

	metadataRecord := createRecordParams("/etc/nginx/ssl/metadata.pem", "/etc/nginx/ssl/metadata.key")
	filesRecord := createRecordParams(firstCertificatePath, firstKeyPath)
	updateRecord := createRecordParams(firstCertificatePath, firstKeyPath)
	updateRecord["name"] = "updated.example.com"
	updateRecord["domains"] = []string{"updated.example.com", "www.updated.example.com"}
	updateRecord["auto_cert"] = 2
	updateRecord["challenge_method"] = "dns01"
	updateRecord["payload"] = map[string]any{"enable_common_name": true}
	updateFilesRecord := createRecordParams(secondCertificatePath, secondKeyPath)
	updateFilesRecord["name"] = "updated.example.com"

	input := strings.Join([]string{
		moduleRequest(t, "certs.create", createParams(metadataRecord)),
		moduleRequest(t, "certs.create", writePairParams(createParams(filesRecord), certificatePEM, keyPEM, dir)),
		moduleRequest(t, "certs.update", map[string]any{"node_key": testNodeKey, "legacy_id": 2, "record": updateRecord}),
		moduleRequest(t, "certs.update", writePairParams(map[string]any{"node_key": testNodeKey, "legacy_id": 2, "record": updateFilesRecord}, certificatePEM, keyPEM, dir)),
		moduleRequest(t, "certs.update", map[string]any{"node_key": testNodeKey, "uid": "33333333-3333-4333-8333-333333333333", "record": metadataRecord}),
		moduleRequest(t, "certs.create", map[string]any{"node_key": testNodeKey, "record": createRecordParams("/etc/nginx/ssl/x.pem", "/etc/nginx/ssl/x.key"), "certificate_pem": "CERT"}),
		moduleRequest(t, "certs.create", writePairParams(createParams(createRecordParams(filepath.Join(t.TempDir(), "x.pem"), filepath.Join(t.TempDir(), "x.key"))), certificatePEM, keyPEM, dir)),
		moduleRequest(t, "certs.create", createParams(createRecordParams("/etc/nginx/ssl/third.pem", "/etc/nginx/ssl/third.key"))),
		moduleRequest(t, "certs.list", map[string]any{"limit": 10}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 9 {
		t.Fatalf("got %d responses, want 9", len(responses))
	}

	first := moduleCertificate(t, responses[0])
	if first["legacy_id"] != float64(1) {
		t.Fatalf("first create legacy_id = %v, want 1", first["legacy_id"])
	}
	firstUID, _ := first["uid"].(string)
	if _, err := certshard.NormalizeUID(firstUID); err != nil {
		t.Fatalf("first create uid = %q (err %v)", firstUID, err)
	}
	if files, ok := first["files"].([]any); ok && len(files) != 0 {
		t.Fatalf("metadata create files = %v, want none", first["files"])
	}

	second := moduleCertificate(t, responses[1])
	if second["legacy_id"] != float64(2) {
		t.Fatalf("second create legacy_id = %v, want 2", second["legacy_id"])
	}
	secondUID, _ := second["uid"].(string)
	for path, perm := range map[string]os.FileMode{
		firstCertificatePath: 0o644,
		firstKeyPath:         0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat written file %s: %v", path, err)
		}
		if info.Mode().Perm() != perm {
			t.Fatalf("%s mode = %04o, want %04o", path, info.Mode().Perm(), perm)
		}
	}
	if storedKey, err := os.ReadFile(firstKeyPath); err != nil || !bytes.Equal(storedKey, keyPEM) {
		t.Fatalf("written key does not match the request (err %v)", err)
	}

	updated := moduleCertificate(t, responses[2])
	if updated["uid"] != secondUID {
		t.Fatalf("metadata update uid = %v, want %v", updated["uid"], secondUID)
	}
	if updated["legacy_id"] != float64(2) {
		t.Fatalf("metadata update legacy_id = %v, want 2", updated["legacy_id"])
	}
	if updated["name"] != "updated.example.com" || updated["auto_cert"] != float64(2) {
		t.Fatalf("metadata update = %v", updated)
	}

	withFiles := moduleCertificate(t, responses[3])
	if withFiles["legacy_id"] != float64(2) || withFiles["uid"] != secondUID {
		t.Fatalf("file update identity = %v/%v", withFiles["legacy_id"], withFiles["uid"])
	}
	fingerprint, _ := withFiles["fingerprint"].(string)
	if len(fingerprint) != 64 {
		t.Fatalf("file update fingerprint = %q, want a sha256 hex", fingerprint)
	}
	storedCertificate, err := os.ReadFile(secondCertificatePath)
	if err != nil || !bytes.Equal(storedCertificate, certificatePEM) {
		t.Fatalf("updated certificate file does not match the request (err %v)", err)
	}
	storedKey, err := os.ReadFile(secondKeyPath)
	if err != nil || !bytes.Equal(storedKey, keyPEM) {
		t.Fatalf("updated key file does not match the request (err %v)", err)
	}
	updatedFiles, _ := withFiles["files"].([]any)
	if len(updatedFiles) != 2 {
		t.Fatalf("file update left stale file metadata: %v", withFiles["files"])
	}

	requireModuleError(t, responses[4], "not found")
	if responses[4]["code"] != certnode.CodeCertificateNotFound {
		t.Fatalf("missing update code = %v, want %s", responses[4]["code"], certnode.CodeCertificateNotFound)
	}
	requireModuleError(t, responses[5], "must be supplied together")
	requireModuleError(t, responses[6], "not under an allowed root")
	third := moduleCertificate(t, responses[7])
	if third["legacy_id"] != float64(3) {
		t.Fatalf("third create legacy_id = %v, want 3", third["legacy_id"])
	}
	requireModuleOK(t, responses[8])
	if responses[8]["count"] != float64(3) {
		t.Fatalf("list count = %v, want 3", responses[8]["count"])
	}

	// No response may carry the certificate or the private key bytes.
	rawResponses, err := json.Marshal(responses)
	if err != nil {
		t.Fatalf("marshal responses: %v", err)
	}
	if bytes.Contains(rawResponses, keyPEM) || bytes.Contains(rawResponses, certificatePEM) ||
		strings.Contains(string(rawResponses), "BEGIN PRIVATE KEY") {
		t.Fatalf("responses leak certificate material")
	}
	// The database and its WAL sidecar never hold the plaintext key.
	for _, path := range []string{
		filepath.Join(root, testNodeKey, "node.db"),
		filepath.Join(root, testNodeKey, "node.db-wal"),
	} {
		data, readErr := os.ReadFile(path)
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		if bytes.Contains(data, keyPEM) || strings.Contains(string(data), "BEGIN PRIVATE KEY") {
			t.Fatalf("plaintext private key found in %s", path)
		}
	}
}

// TestModuleCreateAndUpdateValidation covers the protocol-level validation of
// the two new actions.
func TestModuleCreateAndUpdateValidation(t *testing.T) {
	root := filepath.Join(t.TempDir(), "module-data")
	setModuleEnv(t, root, testNodeKey, "")
	t.Setenv(envWorker, "1")

	withUID := createRecordParams("/etc/nginx/ssl/uid.pem", "/etc/nginx/ssl/uid.key")
	withUID["uid"] = testUIDA
	withLegacyID := createRecordParams("/etc/nginx/ssl/legacy.pem", "/etc/nginx/ssl/legacy.key")
	withLegacyID["legacy_id"] = 5
	noPaths := createRecordParams("", "")
	updateRecord := createRecordParams("/etc/nginx/ssl/update.pem", "/etc/nginx/ssl/update.key")

	input := strings.Join([]string{
		moduleRequest(t, "certs.create", createParams(withUID)),
		moduleRequest(t, "certs.create", createParams(withLegacyID)),
		moduleRequest(t, "certs.create", createParams(noPaths)),
		moduleRequest(t, "certs.update", map[string]any{"node_key": testNodeKey, "record": updateRecord}),
		moduleRequest(t, "certs.create", map[string]any{"node_key": testNodeKey, "record": updateRecord, "mirror_node_key": "x"}),
	}, "\n")
	responses := runModule(t, input)
	if len(responses) != 5 {
		t.Fatalf("got %d responses, want 5", len(responses))
	}
	requireModuleError(t, responses[0], "record.uid")
	requireModuleError(t, responses[1], "record.legacy_id")
	requireModuleError(t, responses[2], "record.ssl_certificate_path")
	requireModuleError(t, responses[3], "params.uid or params.legacy_id")
	requireModuleOK(t, responses[4])
}
