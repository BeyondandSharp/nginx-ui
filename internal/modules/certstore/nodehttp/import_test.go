package nodehttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// importTestBody builds a valid import body for the configured nginx directory.
// A nil override removes the key, which exercises the missing-field validation.
func importTestBody(t *testing.T, overrides map[string]any) []byte {
	t.Helper()
	sslDir := nginx.GetConfPath("ssl")
	body := map[string]any{
		"name":                     "imported.example.com",
		"ssl_certificate_path":     filepath.Join(sslDir, "imported.pem"),
		"ssl_certificate_key_path": filepath.Join(sslDir, "imported.key"),
	}
	for key, value := range overrides {
		if value == nil {
			delete(body, key)
			continue
		}
		body[key] = value
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return raw
}

func serveImport(t *testing.T, dispatcher *Dispatcher, body []byte, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/cert_import", bytes.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeImport(context)
	return recorder
}

// importTestPair writes a certificate and private key below dir and returns an
// import body that names them.
func importTestPair(t *testing.T, dir string, overrides map[string]any) (string, string, []byte) {
	t.Helper()
	certPath, keyPath := writeTestCertificatePair(t, dir)
	if overrides == nil {
		overrides = map[string]any{}
	}
	overrides["ssl_certificate_path"] = certPath
	overrides["ssl_certificate_key_path"] = keyPath
	return certPath, keyPath, importTestBody(t, overrides)
}

func TestServeImportCreatesLocalRecord(t *testing.T) {
	testNginxConfig(t)
	confDir := filepath.Clean(nginx.GetConfPath())
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath, body := importTestPair(t, sslDir, nil)

	created := sampleNodeCertificate(31)
	created.Name = "imported.example.com"
	created.Domains = []string{"written.example.com"}
	created.SSLCertificatePath = certPath
	created.SSLCertificateKeyPath = keyPath
	created.AutoCert = model.AutoCertDisabled
	created.KeyType = "EC256"
	client := &fakeNodeClient{
		getByPathErr: fmt.Errorf("%w: ssl_certificate_path %q on node 0", nodeapi.ErrNotFound, certPath),
		createResult: created,
	}
	dispatcher := localDispatcher(t, client)

	recorder := serveImport(t, dispatcher, body, nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The node record is looked up by the resolved path first.
	require.Equal(t, 1, client.getByPathCalls)
	require.Equal(t, certPath, client.getByPathPath)
	require.Nil(t, client.getByPathNode)
	require.Nil(t, client.getByPathAgent)

	// A missing record is created through the local node module.
	require.Equal(t, 0, client.updateCalls)
	require.Equal(t, 1, client.createCalls)
	require.Nil(t, client.createNode)
	require.Nil(t, client.createAgent)
	require.Equal(t, "imported.example.com", client.createRequest.Name)
	require.Equal(t, []string{"written.example.com"}, client.createRequest.Domains)
	require.Equal(t, certPath, client.createRequest.SSLCertificatePath)
	require.Equal(t, keyPath, client.createRequest.SSLCertificateKeyPath)
	require.Contains(t, client.createRequest.SSLCertificate, "BEGIN CERTIFICATE")
	require.Contains(t, client.createRequest.SSLCertificateKey, "BEGIN PRIVATE KEY")
	require.Equal(t, model.AutoCertDisabled, client.createRequest.AutoCert)
	require.Equal(t, "EC256", client.createRequest.KeyType)
	require.Equal(t, []string{confDir, sslDir}, client.createRequest.AllowedRoots)
	require.Zero(t, client.createRequest.IssueNodeID)

	// The local transformer keeps the file-backed fields of the old handler.
	payload := decodeCertificate(t, recorder)
	require.Equal(t, uint64(31), payload.ID)
	require.Equal(t, "imported.example.com", payload.Name)
	require.Equal(t, []string{"written.example.com"}, payload.Domains)
	require.Contains(t, payload.SSLCertificate, "BEGIN CERTIFICATE")
	require.Contains(t, payload.SSLCertificateKey, "BEGIN PRIVATE KEY")
	require.NotNil(t, payload.CertificateInfo)
	require.Equal(t, "not_applicable", payload.DeploymentStatus.State)
}

func TestServeImportUpdatesExistingRecordByPath(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath, body := importTestPair(t, sslDir, map[string]any{
		"name": "imported.example.com",
	})

	existing := sampleNodeCertificate(7)
	existing.Name = "existing.example.com"
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	existing.Filename = "existing.conf"
	existing.ChallengeMethod = model.CertChallengeMethodDNS01
	existing.Profile = "shortlived"
	existing.DNSCredentialID = 4
	existing.ACMEUserID = 5
	existing.SyncNodeIDs = []uint64{2, 3}
	existing.IssueNodeID = 3
	existing.MustStaple = true
	existing.EnableCommonName = true
	existing.RevokeOld = true
	updated := existing
	updated.Name = "imported.example.com"
	updated.Domains = []string{"written.example.com"}
	updated.AutoCert = model.AutoCertDisabled
	updated.KeyType = "EC256"
	client := &fakeNodeClient{getByPathResult: existing, updateResult: updated}
	dispatcher := localDispatcher(t, client)

	recorder := serveImport(t, dispatcher, body, nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The matched record is updated by its transitional legacy id instead of
	// creating a duplicate.
	require.Equal(t, 1, client.getByPathCalls)
	require.Equal(t, certPath, client.getByPathPath)
	require.Equal(t, 0, client.createCalls)
	require.Equal(t, 1, client.updateCalls)
	require.Equal(t, uint64(7), client.updateID)

	request := client.updateRequest
	require.Equal(t, "imported.example.com", request.Name)
	require.Equal(t, []string{"written.example.com"}, request.Domains)
	require.Equal(t, certPath, request.SSLCertificatePath)
	require.Equal(t, keyPath, request.SSLCertificateKeyPath)
	require.Equal(t, model.AutoCertDisabled, request.AutoCert)
	require.Equal(t, "EC256", request.KeyType)
	require.Contains(t, request.SSLCertificate, "BEGIN CERTIFICATE")
	require.Contains(t, request.SSLCertificateKey, "BEGIN PRIVATE KEY")
	// Fields the import does not own survive the full-field node update.
	require.Equal(t, "existing.conf", request.Filename)
	require.Equal(t, model.CertChallengeMethodDNS01, request.ChallengeMethod)
	require.Equal(t, "shortlived", request.Profile)
	require.Equal(t, uint64(4), request.DNSCredentialID)
	require.Equal(t, uint64(5), request.ACMEUserID)
	require.Equal(t, []uint64{2, 3}, request.SyncNodeIDs)
	require.Equal(t, uint64(3), request.IssueNodeID)
	require.True(t, request.MustStaple)
	require.True(t, request.EnableCommonName)
	require.True(t, request.RevokeOld)
	require.NotEmpty(t, request.AllowedRoots)

	payload := decodeCertificate(t, recorder)
	require.Equal(t, uint64(7), payload.ID)
	require.Contains(t, payload.SSLCertificate, "BEGIN CERTIFICATE")
	require.NotNil(t, payload.CertificateInfo)
}

func TestServeImportNamesRecordFromThePairDirectory(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath, _ := importTestPair(t, filepath.Join(sslDir, "named"), nil)
	created := sampleNodeCertificate(32)
	created.Name = "named"
	created.SSLCertificatePath = certPath
	created.SSLCertificateKeyPath = keyPath
	client := &fakeNodeClient{
		getByPathErr: fmt.Errorf("%w: ssl_certificate_path %q on node 0", nodeapi.ErrNotFound, certPath),
		createResult: created,
	}
	recorder := serveImport(t, localDispatcher(t, client), importTestBody(t, map[string]any{
		"name":                     nil,
		"ssl_certificate_path":     certPath,
		"ssl_certificate_key_path": keyPath,
	}), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "named", client.createRequest.Name)
}

func TestServeImportRejectsRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	runtimeNode := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client := &fakeNodeClient{}

	recorder := serveImport(t, localDispatcher(t, client), importTestBody(t, map[string]any{
		"ssl_certificate_path":     nginx.GetConfPath("ssl") + "/missing.pem",
		"ssl_certificate_key_path": nginx.GetConfPath("ssl") + "/missing.key",
	}), runtimeNode)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "only available on the local node")
	require.Zero(t, client.getByPathCalls)
	require.Zero(t, client.createCalls)
	require.Zero(t, client.updateCalls)
}

func TestServeImportRejectsPairOutsideTheNginxConfiguration(t *testing.T) {
	testNginxConfig(t)
	outside := t.TempDir()
	certPath, keyPath := writeTestCertificatePair(t, outside)
	client := &fakeNodeClient{}

	recorder := serveImport(t, localDispatcher(t, client), importTestBody(t, map[string]any{
		"ssl_certificate_path":     certPath,
		"ssl_certificate_key_path": keyPath,
	}), nil)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "nginx configuration directory")
	require.Zero(t, client.getByPathCalls)
	require.Zero(t, client.createCalls)
	require.Zero(t, client.updateCalls)
}

func TestServeImportRejectsInvalidPair(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	validCert, validKey := writeTestCertificatePair(t, filepath.Join(sslDir, "valid"))
	otherCert, otherKey := writeTestCertificatePair(t, filepath.Join(sslDir, "other"))
	brokenCert, brokenKey := writeTestCertificatePair(t, filepath.Join(sslDir, "broken"))
	require.NoError(t, os.WriteFile(brokenCert, []byte("not a certificate"), 0o644))

	tests := []struct {
		name string
		body []byte
	}{
		{name: "missing certificate path", body: importTestBody(t, map[string]any{"ssl_certificate_path": nil})},
		{name: "missing key path", body: importTestBody(t, map[string]any{"ssl_certificate_key_path": nil})},
		{name: "missing files", body: importTestBody(t, map[string]any{
			"ssl_certificate_path":     filepath.Join(sslDir, "absent.pem"),
			"ssl_certificate_key_path": filepath.Join(sslDir, "absent.key"),
		})},
		{name: "invalid certificate", body: importTestBody(t, map[string]any{
			"ssl_certificate_path":     brokenCert,
			"ssl_certificate_key_path": brokenKey,
		})},
		{name: "mismatched key", body: importTestBody(t, map[string]any{
			"ssl_certificate_path":     validCert,
			"ssl_certificate_key_path": otherKey,
		})},
		{name: "invalid key type", body: importTestBody(t, map[string]any{
			"ssl_certificate_path":     validCert,
			"ssl_certificate_key_path": validKey,
			"key_type":                 "Ed25519",
		})},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeNodeClient{}
			recorder := serveImport(t, localDispatcher(t, client), test.body, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Zero(t, client.getByPathCalls)
			require.Zero(t, client.createCalls)
			require.Zero(t, client.updateCalls)
		})
	}

	// The certificate and the private key must be supplied by different files
	// even when both parse: the pair itself is what the import records.
	require.NotEqual(t, validCert, otherCert)
	require.NotEqual(t, validKey, otherKey)
}

func TestServeImportRejectsInvalidJSON(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{}
	recorder := serveImport(t, localDispatcher(t, client), []byte("{"), nil)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Zero(t, client.getByPathCalls)
}

func TestServeImportModuleUnavailableAnswers409(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath, body := importTestPair(t, sslDir, nil)
	unavailable := errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)

	t.Run("lookup", func(t *testing.T) {
		client := &fakeNodeClient{getByPathErr: unavailable}
		recorder := serveImport(t, localDispatcher(t, client), body, nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})

	t.Run("create", func(t *testing.T) {
		client := &fakeNodeClient{
			getByPathErr: fmt.Errorf("%w: ssl_certificate_path %q on node 0", nodeapi.ErrNotFound, certPath),
			createErr:    unavailable,
		}
		recorder := serveImport(t, localDispatcher(t, client), body, nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})

	t.Run("update", func(t *testing.T) {
		existing := sampleNodeCertificate(9)
		existing.SSLCertificatePath = certPath
		existing.SSLCertificateKeyPath = keyPath
		client := &fakeNodeClient{getByPathResult: existing, updateErr: unavailable}
		recorder := serveImport(t, localDispatcher(t, client), body, nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})
}

func TestServeImportDecodeFailureAnswers500(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath, body := importTestPair(t, sslDir, nil)
	existing := sampleNodeCertificate(9)
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath

	t.Run("lookup", func(t *testing.T) {
		client := &fakeNodeClient{getByPathErr: errors.New("decode certificate at path of node 0: unexpected end of JSON input")}
		recorder := serveImport(t, localDispatcher(t, client), body, nil)
		require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	})

	t.Run("create", func(t *testing.T) {
		client := &fakeNodeClient{
			getByPathErr: fmt.Errorf("%w: ssl_certificate_path %q on node 0", nodeapi.ErrNotFound, certPath),
			createErr:    errors.New("decode certificate create of node 0: unexpected end of JSON input"),
		}
		recorder := serveImport(t, localDispatcher(t, client), body, nil)
		require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	})

	t.Run("update", func(t *testing.T) {
		client := &fakeNodeClient{
			getByPathResult: existing,
			updateErr:       errors.New("map certificate update of node 0: legacy_id must not be negative"),
		}
		recorder := serveImport(t, localDispatcher(t, client), body, nil)
		require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	})
}

func TestServeImportRecordWithoutLegacyIDAnswers500(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath, body := importTestPair(t, sslDir, nil)
	existing := sampleNodeCertificate(0)
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	client := &fakeNodeClient{getByPathResult: existing}

	recorder := serveImport(t, localDispatcher(t, client), body, nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "legacy id")
	require.Zero(t, client.createCalls)
	require.Zero(t, client.updateCalls)
}

func TestPackageServeImportUsesTheDefaultDispatcher(t *testing.T) {
	testNginxConfig(t)
	original := defaultDispatcher
	t.Cleanup(func() {
		defaultDispatcher = original
	})
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath, body := importTestPair(t, sslDir, nil)
	created := sampleNodeCertificate(35)
	created.SSLCertificatePath = certPath
	created.SSLCertificateKeyPath = keyPath
	client := &fakeNodeClient{
		getByPathErr: fmt.Errorf("%w: ssl_certificate_path %q on node 0", nodeapi.ErrNotFound, certPath),
		createResult: created,
	}
	defaultDispatcher = localDispatcher(t, client)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/cert_import", bytes.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	ServeImport(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.createCalls)
}
