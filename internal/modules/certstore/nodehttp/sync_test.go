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

	"github.com/0xJacky/Nginx-UI/internal/cert"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/go-acme/lego/v5/certcrypto"
	"github.com/stretchr/testify/require"
)

// syncHealth scripts the nginx control seams of a sync handler test. The
// callbacks receive the 1-based call number so a test can fail the baseline
// health check, the post-write test or a reload independently.
type syncHealth struct {
	testCalls   int
	reloadCalls int
	onTest      func(call int) error
	onReload    func(call int) error
}

// newSyncDispatcher returns a local dispatcher whose nginx test and reload
// seams are scripted, so no nginx binary is needed.
func newSyncDispatcher(t *testing.T, client Client, health *syncHealth) *Dispatcher {
	t.Helper()
	dispatcher := localDispatcher(t, client)
	dispatcher.testConfig = func() error {
		health.testCalls++
		if health.onTest != nil {
			return health.onTest(health.testCalls)
		}
		return nil
	}
	dispatcher.reload = func() error {
		health.reloadCalls++
		if health.onReload != nil {
			return health.onReload(health.reloadCalls)
		}
		return nil
	}
	return dispatcher
}

// serveSync drives the sync handler with one JSON body.
func serveSync(t *testing.T, dispatcher *Dispatcher, body []byte, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPut, "/api/cert_sync", bytes.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeSync(context)
	return recorder
}

// readTestPEM returns the exact contents of a written PEM file.
func readTestPEM(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// syncTestPayload builds a sync payload whose PEM pair does not match the pair
// written at the target paths.
func syncTestPayload(t *testing.T, name, certPath, keyPath string) (cert.SyncCertificatePayload, string, string) {
	t.Helper()
	sourceCert, sourceKey := writeTestCertificatePair(t, t.TempDir())
	certificatePEM := readTestPEM(t, sourceCert)
	keyPEM := readTestPEM(t, sourceKey)
	return cert.SyncCertificatePayload{
		Name:                  name,
		SSLCertificatePath:    certPath,
		SSLCertificateKeyPath: keyPath,
		SSLCertificate:        certificatePEM,
		SSLCertificateKey:     keyPEM,
		KeyType:               certcrypto.EC256,
	}, certificatePEM, keyPEM
}

// syncTestBody marshals one sync payload.
func syncTestBody(t *testing.T, payload cert.SyncCertificatePayload) []byte {
	t.Helper()
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	return body
}

// syncTestResult is the response shape of the sync handler.
type syncTestResult struct {
	Message       string `json:"message"`
	ReloadPending bool   `json:"reload_pending"`
}

func decodeSyncResult(t *testing.T, recorder *httptest.ResponseRecorder) syncTestResult {
	t.Helper()
	var result syncTestResult
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result), recorder.Body.String())
	return result
}

// TestServeSyncCreatesLocalRecord proves the first sync of a pair creates the
// node record with the supplied PEMs, so the node records the fingerprint and
// file metadata, then tests and reloads nginx.
func TestServeSyncCreatesLocalRecord(t *testing.T) {
	testNginxConfig(t)
	confDir := filepath.Clean(nginx.GetConfPath())
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	payload, certificatePEM, keyPEM := syncTestPayload(t, "synced.example.com", certPath, keyPath)

	created := sampleNodeCertificate(41)
	created.Name = payload.Name
	created.SSLCertificatePath = certPath
	created.SSLCertificateKeyPath = keyPath
	created.AutoCert = model.AutoCertSync
	client := &fakeNodeClient{
		getByPathErr: fmt.Errorf("%w: ssl_certificate_path %q on node 0", nodeapi.ErrNotFound, certPath),
		createResult: created,
	}
	health := &syncHealth{}
	recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	result := decodeSyncResult(t, recorder)
	require.Equal(t, "ok", result.Message)
	require.False(t, result.ReloadPending)
	require.NotContains(t, recorder.Body.String(), "BEGIN CERTIFICATE")
	require.NotContains(t, recorder.Body.String(), "BEGIN PRIVATE KEY")

	require.Equal(t, 1, client.getByPathCalls)
	require.Equal(t, certPath, client.getByPathPath)
	require.Nil(t, client.getByPathNode)
	require.Nil(t, client.getByPathAgent)
	require.Zero(t, client.updateCalls)
	require.Equal(t, 1, client.createCalls)
	require.Nil(t, client.createNode)
	require.Nil(t, client.createAgent)
	request := client.createRequest
	require.Equal(t, "synced.example.com", request.Name)
	require.Equal(t, certPath, request.SSLCertificatePath)
	require.Equal(t, keyPath, request.SSLCertificateKeyPath)
	require.Equal(t, certificatePEM, request.SSLCertificate)
	require.Equal(t, keyPEM, request.SSLCertificateKey)
	require.Equal(t, model.AutoCertSync, request.AutoCert)
	require.Equal(t, "EC256", request.KeyType)
	require.Equal(t, []string{confDir, sslDir}, request.AllowedRoots)

	// One baseline health check before the write and one after it.
	require.Equal(t, 2, health.testCalls)
	require.Equal(t, 1, health.reloadCalls)
}

// TestServeSyncUpdatesExistingRecord proves a sync of an existing record
// replaces it with the supplied PEM pair and keeps the fields a sync does not
// own.
func TestServeSyncUpdatesExistingRecord(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	payload, certificatePEM, keyPEM := syncTestPayload(t, "synced.example.com", certPath, keyPath)

	existing := sampleNodeCertificate(7)
	existing.Name = "synced.example.com"
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	existing.KeyType = "EC256"
	existing.Filename = "existing.conf"
	existing.AutoCert = model.AutoCertEnabled
	existing.SelfSignedConfig = nil
	updated := existing
	updated.Name = payload.Name
	client := &fakeNodeClient{getByPathResult: existing, updateResult: updated}
	health := &syncHealth{}
	recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "ok", decodeSyncResult(t, recorder).Message)

	require.Equal(t, 1, client.getByPathCalls)
	require.Zero(t, client.createCalls)
	require.Equal(t, 1, client.updateCalls)
	require.Equal(t, uint64(7), client.updateID)
	require.Nil(t, client.updateNode)
	require.Nil(t, client.updateAgent)
	request := client.updateRequest
	require.Equal(t, certificatePEM, request.SSLCertificate)
	require.Equal(t, keyPEM, request.SSLCertificateKey)
	require.Equal(t, "synced.example.com", request.Name)
	require.Equal(t, certPath, request.SSLCertificatePath)
	require.Equal(t, keyPath, request.SSLCertificateKeyPath)
	require.Equal(t, "EC256", request.KeyType)
	// The full-field node update keeps the fields the sync does not own.
	require.Equal(t, model.AutoCertEnabled, request.AutoCert)
	require.Equal(t, "existing.conf", request.Filename)
	require.Equal(t, existing.Domains, request.Domains)
	require.Equal(t, existing.SyncNodeIDs, request.SyncNodeIDs)
	require.Equal(t, existing.IssueNodeID, request.IssueNodeID)
	require.True(t, request.MustStaple)
	require.NotEmpty(t, request.AllowedRoots)

	require.Equal(t, 2, health.testCalls)
	require.Equal(t, 1, health.reloadCalls)
}

// TestServeSyncIdenticalFilesOnlyEnsureMetadata proves an unchanged pair never
// rewrites the files and never tests or reloads nginx. A missing record is
// created metadata-only; a matching record needs no node action; a record with
// stale metadata is updated metadata-only.
func TestServeSyncIdenticalFilesOnlyEnsureMetadata(t *testing.T) {
	t.Run("missing record", func(t *testing.T) {
		testNginxConfig(t)
		sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
		certPath, keyPath := writeTestCertificatePair(t, sslDir)
		payload := cert.SyncCertificatePayload{
			Name:                  "synced.example.com",
			SSLCertificatePath:    certPath,
			SSLCertificateKeyPath: keyPath,
			SSLCertificate:        readTestPEM(t, certPath),
			SSLCertificateKey:     readTestPEM(t, keyPath),
			KeyType:               certcrypto.EC256,
		}
		created := sampleNodeCertificate(42)
		created.Name = payload.Name
		created.SSLCertificatePath = certPath
		created.SSLCertificateKeyPath = keyPath
		created.AutoCert = model.AutoCertSync
		client := &fakeNodeClient{
			getByPathErr: fmt.Errorf("%w: ssl_certificate_path %q on node 0", nodeapi.ErrNotFound, certPath),
			createResult: created,
		}
		health := &syncHealth{}
		recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		require.Equal(t, "ok", decodeSyncResult(t, recorder).Message)
		require.Zero(t, client.updateCalls)
		require.Equal(t, 1, client.createCalls)
		require.Empty(t, client.createRequest.SSLCertificate)
		require.Empty(t, client.createRequest.SSLCertificateKey)
		require.Equal(t, model.AutoCertSync, client.createRequest.AutoCert)
		require.Equal(t, "EC256", client.createRequest.KeyType)
		require.Zero(t, health.testCalls)
		require.Zero(t, health.reloadCalls)
	})

	t.Run("matching record", func(t *testing.T) {
		testNginxConfig(t)
		sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
		certPath, keyPath := writeTestCertificatePair(t, sslDir)
		payload := cert.SyncCertificatePayload{
			Name:                  "synced.example.com",
			SSLCertificatePath:    certPath,
			SSLCertificateKeyPath: keyPath,
			SSLCertificate:        readTestPEM(t, certPath),
			SSLCertificateKey:     readTestPEM(t, keyPath),
			KeyType:               certcrypto.EC256,
		}
		existing := sampleNodeCertificate(7)
		existing.Name = payload.Name
		existing.SSLCertificatePath = certPath
		existing.SSLCertificateKeyPath = keyPath
		existing.KeyType = "EC256"
		client := &fakeNodeClient{getByPathResult: existing}
		health := &syncHealth{}
		recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		require.Zero(t, client.createCalls)
		require.Zero(t, client.updateCalls)
		require.Zero(t, health.testCalls)
		require.Zero(t, health.reloadCalls)
	})

	t.Run("stale metadata", func(t *testing.T) {
		testNginxConfig(t)
		sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
		certPath, keyPath := writeTestCertificatePair(t, sslDir)
		payload := cert.SyncCertificatePayload{
			Name:                  "synced.example.com",
			SSLCertificatePath:    certPath,
			SSLCertificateKeyPath: keyPath,
			SSLCertificate:        readTestPEM(t, certPath),
			SSLCertificateKey:     readTestPEM(t, keyPath),
			KeyType:               certcrypto.EC256,
		}
		existing := sampleNodeCertificate(7)
		existing.Name = payload.Name
		existing.SSLCertificatePath = certPath
		existing.SSLCertificateKeyPath = keyPath
		existing.KeyType = "P256"
		client := &fakeNodeClient{getByPathResult: existing, updateResult: existing}
		health := &syncHealth{}
		recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		require.Zero(t, client.createCalls)
		require.Equal(t, 1, client.updateCalls)
		require.Empty(t, client.updateRequest.SSLCertificate)
		require.Empty(t, client.updateRequest.SSLCertificateKey)
		require.Equal(t, "EC256", client.updateRequest.KeyType)
		require.Zero(t, health.testCalls)
		require.Zero(t, health.reloadCalls)
	})
}

// TestServeSyncRejectsRuntimeNode keeps the route local-node only: a runtime
// node cannot write the controller certificate files.
func TestServeSyncRejectsRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	payload, _, _ := syncTestPayload(t, "synced.example.com", certPath, keyPath)
	node := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client := &fakeNodeClient{}
	recorder := serveSync(t, runtimeDispatcher(t, client, node), syncTestBody(t, payload), node)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "only available on the local node")
	require.Zero(t, client.getByPathCalls)
	require.Zero(t, client.createCalls)
	require.Zero(t, client.updateCalls)
}

// TestServeSyncValidationAnswers400 applies the old controller validation
// before any node action runs.
func TestServeSyncValidationAnswers400(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	validPEM := readTestPEM(t, certPath)
	validKeyPEM := readTestPEM(t, keyPath)
	otherCert, otherKey := writeTestCertificatePair(t, t.TempDir())
	otherCertPEM := readTestPEM(t, otherCert)
	otherKeyPEM := readTestPEM(t, otherKey)
	require.NotEqual(t, validPEM, otherCertPEM)
	require.NotEqual(t, validKeyPEM, otherKeyPEM)

	base := func() cert.SyncCertificatePayload {
		return cert.SyncCertificatePayload{
			Name:                  "synced.example.com",
			SSLCertificatePath:    certPath,
			SSLCertificateKeyPath: keyPath,
			SSLCertificate:        validPEM,
			SSLCertificateKey:     validKeyPEM,
			KeyType:               certcrypto.EC256,
		}
	}
	tests := []struct {
		name string
		body []byte
	}{
		{name: "invalid JSON", body: []byte("{")},
		{name: "missing certificate PEM", body: func() []byte {
			p := base()
			p.SSLCertificate = ""
			return syncTestBody(t, p)
		}()},
		{name: "missing key PEM", body: func() []byte {
			p := base()
			p.SSLCertificateKey = ""
			return syncTestBody(t, p)
		}()},
		{name: "mismatched pair", body: func() []byte {
			p := base()
			p.SSLCertificateKey = otherKeyPEM
			return syncTestBody(t, p)
		}()},
		{name: "certificate and key from different pairs", body: func() []byte {
			p := base()
			p.SSLCertificate = otherCertPEM
			return syncTestBody(t, p)
		}()},
		{name: "same paths", body: func() []byte {
			p := base()
			p.SSLCertificateKeyPath = certPath
			return syncTestBody(t, p)
		}()},
		{name: "outside the nginx configuration directory", body: func() []byte {
			p := base()
			p.SSLCertificatePath = filepath.Join(t.TempDir(), "outside.pem")
			return syncTestBody(t, p)
		}()},
		{name: "reserved configuration path", body: func() []byte {
			p := base()
			p.SSLCertificatePath = filepath.Join(nginx.GetConfPath(), "reserved.conf")
			return syncTestBody(t, p)
		}()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeNodeClient{}
			health := &syncHealth{}
			recorder := serveSync(t, newSyncDispatcher(t, client, health), test.body, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Zero(t, client.getByPathCalls)
			require.Zero(t, client.createCalls)
			require.Zero(t, client.updateCalls)
			require.Zero(t, health.testCalls)
			require.Zero(t, health.reloadCalls)
		})
	}
}

// TestServeSyncModuleUnavailableAnswers409 keeps the strict availability
// mapping of the certificate node module. The record lookup is the first node
// call, so an unavailable module is always reported there; a later create or
// update failure is a write failure and answers 500.
func TestServeSyncModuleUnavailableAnswers409(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	payload, _, _ := syncTestPayload(t, "synced.example.com", certPath, keyPath)
	unavailable := errors.New("activate the certificate node module: module is not enabled")

	client := &fakeNodeClient{getByPathErr: unavailable}
	recorder := serveSync(t, newSyncDispatcher(t, client, &syncHealth{}), syncTestBody(t, payload), nil)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	require.Zero(t, client.createCalls)
	require.Zero(t, client.updateCalls)
}

// TestServeSyncWriteFailureRestoresSnapshots proves a node write that wrote the
// new pair before failing puts the previous files back.
func TestServeSyncWriteFailureRestoresSnapshots(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	originalCert := readTestPEM(t, certPath)
	originalKey := readTestPEM(t, keyPath)
	payload, certificatePEM, keyPEM := syncTestPayload(t, "synced.example.com", certPath, keyPath)

	existing := sampleNodeCertificate(7)
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getByPathResult: existing}}
	client.updateFn = func(_ uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		// Simulate a node that replaced the files before failing the record.
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte(request.SSLCertificate), 0o644))
		require.NoError(t, os.WriteFile(request.SSLCertificateKeyPath, []byte(request.SSLCertificateKey), 0o600))
		return nodeapi.Certificate{}, errors.New("certificate shard write failed")
	}
	health := &syncHealth{}
	recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "write the certificate pair")
	require.NotContains(t, recorder.Body.String(), "rollback failed")
	require.Equal(t, 1, client.updateCalls)
	require.Equal(t, certificatePEM, client.updateRequest.SSLCertificate)
	require.Equal(t, keyPEM, client.updateRequest.SSLCertificateKey)
	require.Equal(t, originalCert, readTestPEM(t, certPath))
	require.Equal(t, originalKey, readTestPEM(t, keyPath))
	// Only the baseline health check ran; a failed write is not reloaded.
	require.Equal(t, 1, health.testCalls)
	require.Zero(t, health.reloadCalls)
}

// TestServeSyncHealthyTestFailureRollsBack proves a previously healthy
// configuration that fails the post-write test is rolled back and reloaded.
func TestServeSyncHealthyTestFailureRollsBack(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	originalCert := readTestPEM(t, certPath)
	originalKey := readTestPEM(t, keyPath)
	payload, _, _ := syncTestPayload(t, "synced.example.com", certPath, keyPath)

	existing := sampleNodeCertificate(7)
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getByPathResult: existing}}
	client.updateFn = func(_ uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte(request.SSLCertificate), 0o644))
		require.NoError(t, os.WriteFile(request.SSLCertificateKeyPath, []byte(request.SSLCertificateKey), 0o600))
		return existing, nil
	}
	health := &syncHealth{onTest: func(call int) error {
		if call == 2 {
			return errors.New("nginx: [emerg] invalid certificate")
		}
		return nil
	}}
	recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "test the nginx configuration")
	require.NotContains(t, recorder.Body.String(), "rollback failed")
	require.Equal(t, originalCert, readTestPEM(t, certPath))
	require.Equal(t, originalKey, readTestPEM(t, keyPath))
	// Baseline, post-write and post-rollback tests; the rollback reload runs.
	require.Equal(t, 3, health.testCalls)
	require.Equal(t, 1, health.reloadCalls)
}

// TestServeSyncUnhealthyConfigStagesPair proves an already unhealthy
// configuration stages the valid pair and reports reload_pending instead of
// rolling it back.
func TestServeSyncUnhealthyConfigStagesPair(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	payload, certificatePEM, keyPEM := syncTestPayload(t, "synced.example.com", certPath, keyPath)

	existing := sampleNodeCertificate(7)
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getByPathResult: existing}}
	client.updateFn = func(_ uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte(request.SSLCertificate), 0o644))
		require.NoError(t, os.WriteFile(request.SSLCertificateKeyPath, []byte(request.SSLCertificateKey), 0o600))
		return existing, nil
	}
	health := &syncHealth{onTest: func(int) error {
		return errors.New("nginx: [emerg] missing certificate")
	}}
	recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	result := decodeSyncResult(t, recorder)
	require.Equal(t, "ok", result.Message)
	require.True(t, result.ReloadPending)
	require.Equal(t, certificatePEM, readTestPEM(t, certPath))
	require.Equal(t, keyPEM, readTestPEM(t, keyPath))
	require.Equal(t, 2, health.testCalls)
	require.Zero(t, health.reloadCalls)
}

// TestServeSyncReloadFailureRollsBack proves a reload failure on a previously
// healthy configuration restores the pair and reloads the restored state.
func TestServeSyncReloadFailureRollsBack(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)
	originalCert := readTestPEM(t, certPath)
	originalKey := readTestPEM(t, keyPath)
	payload, _, _ := syncTestPayload(t, "synced.example.com", certPath, keyPath)

	existing := sampleNodeCertificate(7)
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getByPathResult: existing}}
	client.updateFn = func(_ uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte(request.SSLCertificate), 0o644))
		require.NoError(t, os.WriteFile(request.SSLCertificateKeyPath, []byte(request.SSLCertificateKey), 0o600))
		return existing, nil
	}
	health := &syncHealth{onReload: func(call int) error {
		if call == 1 {
			return errors.New("nginx: [error] reload failed")
		}
		return nil
	}}
	recorder := serveSync(t, newSyncDispatcher(t, client, health), syncTestBody(t, payload), nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "reload nginx")
	require.NotContains(t, recorder.Body.String(), "rollback failed")
	require.Equal(t, originalCert, readTestPEM(t, certPath))
	require.Equal(t, originalKey, readTestPEM(t, keyPath))
	// Baseline, post-write and post-rollback tests; the failed reload and the
	// restored one.
	require.Equal(t, 3, health.testCalls)
	require.Equal(t, 2, health.reloadCalls)
}
