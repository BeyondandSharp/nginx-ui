package nodehttp

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// selfSignedClient wraps the shared fake to script the two node actions of a
// self-signed write. The embedded fake still serves the read and delete calls
// and records the node and client handed to the adapter.
type selfSignedClient struct {
	*fakeNodeClient
	createFn func(nodeapi.CertificateWrite) (nodeapi.Certificate, error)
	updateFn func(uint64, nodeapi.CertificateWrite) (nodeapi.Certificate, error)
}

func (f *selfSignedClient) Create(_ context.Context, node *model.Node, client *agentclient.Client, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
	f.createCalls++
	f.createNode = node
	f.createAgent = client
	f.createRequest = request
	if f.createFn != nil {
		return f.createFn(request)
	}
	return f.createResult, f.createErr
}

func (f *selfSignedClient) Update(_ context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
	f.updateCalls++
	f.updateNode = node
	f.updateAgent = client
	f.updateID = legacyID
	f.updateRequest = request
	if f.updateFn != nil {
		return f.updateFn(legacyID, request)
	}
	return f.updateResult, f.updateErr
}

// selfSignedTestBody builds a valid self-signed body. A nil override removes
// the key, which exercises the required-field validation.
func selfSignedTestBody(t *testing.T, overrides map[string]any) []byte {
	t.Helper()
	body := map[string]any{
		"name":          "selfsigned.example.com",
		"domains":       []string{"selfsigned.example.com"},
		"ip_addresses":  []string{"127.0.0.1", "::1"},
		"key_type":      "P256",
		"validity_days": 30,
		"sync_node_ids": []uint64{2, 3},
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

func serveSelfSignedCreate(t *testing.T, dispatcher *Dispatcher, body []byte, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/self_signed_cert", bytes.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeSelfSignedCreate(context)
	return recorder
}

func serveSelfSignedModify(t *testing.T, dispatcher *Dispatcher, id string, body []byte, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/self_signed_cert/"+id, bytes.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Params = gin.Params{{Key: "id", Value: id}}
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeSelfSignedModify(context)
	return recorder
}

// parseSelfSignedCertificate decodes the generated PEM leaf.
func parseSelfSignedCertificate(t *testing.T, certificatePEM string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(certificatePEM))
	require.NotNil(t, block, "the generated certificate has no PEM block")
	parsed, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	return parsed
}

// selfSignedRecord builds the node answer for one self-signed write result.
func selfSignedRecord(id uint64, request nodeapi.CertificateWrite) nodeapi.Certificate {
	return nodeapi.Certificate{
		ID:                    id,
		LegacyID:              id,
		UID:                   fmt.Sprintf("uid-%d", id),
		NodeKey:               "0",
		Name:                  request.Name,
		Domains:               request.Domains,
		SSLCertificatePath:    request.SSLCertificatePath,
		SSLCertificateKeyPath: request.SSLCertificateKeyPath,
		Fingerprint:           "AA:BB:CC",
		AutoCert:              request.AutoCert,
		KeyType:               request.KeyType,
		SyncNodeIDs:           request.SyncNodeIDs,
		SelfSignedConfig:      request.SelfSignedConfig,
	}
}

// TestServeSelfSignedCreate proves the two-step create: a metadata-only record
// with provisional paths first, then an update carrying the final
// "<slug>_<legacy id>" paths and the generated PEM pair. The node allocates the
// legacy id, so the final directory cannot exist before the create.
func TestServeSelfSignedCreate(t *testing.T) {
	testNginxConfig(t)
	confDir := filepath.Clean(nginx.GetConfPath())
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	provisionalDir := filepath.Join(sslDir, "selfsigned.example.com")
	finalDir := filepath.Join(sslDir, "selfsigned.example.com_77")

	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{}}
	client.createFn = func(request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		// The create is metadata only: no PEM pair may travel with it.
		require.Empty(t, request.SSLCertificate)
		require.Empty(t, request.SSLCertificateKey)
		require.Equal(t, filepath.Join(provisionalDir, "fullchain.cer"), request.SSLCertificatePath)
		require.Equal(t, filepath.Join(provisionalDir, "private.key"), request.SSLCertificateKeyPath)
		return selfSignedRecord(77, request), nil
	}
	client.updateFn = func(id uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		require.Equal(t, uint64(77), id)
		require.NoError(t, os.MkdirAll(filepath.Dir(request.SSLCertificatePath), 0o755))
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte(request.SSLCertificate), 0o644))
		require.NoError(t, os.WriteFile(request.SSLCertificateKeyPath, []byte(request.SSLCertificateKey), 0o600))
		return selfSignedRecord(77, request), nil
	}
	dispatcher := localDispatcher(t, client)
	synced := false
	dispatcher.syncReplicas = func(certModel *model.Cert) error {
		synced = true
		require.Equal(t, uint64(77), certModel.ID)
		require.Equal(t, filepath.Join(finalDir, "fullchain.cer"), certModel.SSLCertificatePath)
		return nil
	}

	recorder := serveSelfSignedCreate(t, dispatcher, selfSignedTestBody(t, nil), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The create carries the metadata and the self-signed parameters only.
	require.Equal(t, 1, client.createCalls)
	require.Nil(t, client.createNode)
	require.Nil(t, client.createAgent)
	require.Equal(t, "selfsigned.example.com", client.createRequest.Name)
	require.Equal(t, []string{"selfsigned.example.com"}, client.createRequest.Domains)
	require.Equal(t, model.AutoCertSelfSigned, client.createRequest.AutoCert)
	require.Equal(t, "EC256", client.createRequest.KeyType)
	require.Equal(t, []uint64{2, 3}, client.createRequest.SyncNodeIDs)
	require.Equal(t, []string{confDir, sslDir}, client.createRequest.AllowedRoots)
	require.Zero(t, client.createRequest.IssueNodeID)
	require.NotNil(t, client.createRequest.SelfSignedConfig)
	require.Equal(t, []string{"127.0.0.1", "::1"}, client.createRequest.SelfSignedConfig.IPAddresses)
	require.Equal(t, 30, client.createRequest.SelfSignedConfig.ValidityDays)

	// The update carries the final paths and the generated PEM pair.
	require.Equal(t, 1, client.updateCalls)
	require.Equal(t, uint64(77), client.updateID)
	require.Nil(t, client.updateNode)
	require.Nil(t, client.updateAgent)
	require.Equal(t, filepath.Join(finalDir, "fullchain.cer"), client.updateRequest.SSLCertificatePath)
	require.Equal(t, filepath.Join(finalDir, "private.key"), client.updateRequest.SSLCertificateKeyPath)
	require.Equal(t, model.AutoCertSelfSigned, client.updateRequest.AutoCert)
	require.Equal(t, []string{confDir, sslDir}, client.updateRequest.AllowedRoots)
	require.Contains(t, client.updateRequest.SSLCertificate, "BEGIN CERTIFICATE")
	require.Contains(t, client.updateRequest.SSLCertificateKey, "BEGIN PRIVATE KEY")
	leaf := parseSelfSignedCertificate(t, client.updateRequest.SSLCertificate)
	require.Equal(t, []string{"selfsigned.example.com"}, leaf.DNSNames)
	require.Len(t, leaf.IPAddresses, 2)
	require.Equal(t, "selfsigned.example.com", leaf.Subject.CommonName)

	// The response exposes the final paths and the stored parameters.
	payload := decodeCertificate(t, recorder)
	require.Equal(t, uint64(77), payload.ID)
	require.Equal(t, filepath.Join(finalDir, "fullchain.cer"), payload.SSLCertificatePath)
	require.Equal(t, filepath.Join(finalDir, "private.key"), payload.SSLCertificateKeyPath)
	require.Equal(t, model.AutoCertSelfSigned, payload.AutoCert)
	require.Contains(t, payload.SSLCertificate, "BEGIN CERTIFICATE")
	require.Contains(t, payload.SSLCertificateKey, "BEGIN PRIVATE KEY")
	require.NotNil(t, payload.SelfSignedConfig)
	require.Equal(t, []string{"127.0.0.1", "::1"}, payload.SelfSignedConfig.IPAddresses)
	require.Equal(t, 30, payload.SelfSignedConfig.ValidityDays)
	require.True(t, synced)
}

// TestServeSelfSignedCreateRollsBack pins the failure policy: when the final
// update fails, the created record is deleted and the partial directory is
// removed, so no orphan record or orphan files survive.
func TestServeSelfSignedCreateRollsBack(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	finalDir := filepath.Join(sslDir, "rollback.example.com_88")
	unavailable := errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)

	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{}}
	client.createFn = func(request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		return selfSignedRecord(88, request), nil
	}
	client.updateFn = func(_ uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		// Simulate a node that wrote the certificate file before failing the
		// record update.
		require.NoError(t, os.MkdirAll(filepath.Dir(request.SSLCertificatePath), 0o755))
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte("partial"), 0o644))
		return nodeapi.Certificate{}, unavailable
	}
	dispatcher := localDispatcher(t, client)
	dispatcher.syncReplicas = func(*model.Cert) error {
		t.Fatal("a failed self-signed generation must not sync replicas")
		return nil
	}

	recorder := serveSelfSignedCreate(t, dispatcher, selfSignedTestBody(t, map[string]any{
		"name":    "rollback.example.com",
		"domains": []string{"rollback.example.com"},
	}), nil)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)

	require.Equal(t, 1, client.deleteCalls)
	require.Equal(t, uint64(88), client.deleteID)
	require.NotEmpty(t, client.deleteRoots)
	require.NoDirExists(t, finalDir)
}

// TestServeSelfSignedCreateRecordFailureSkipsRollback keeps a create that never
// produced a record from deleting anything.
func TestServeSelfSignedCreateRecordFailureSkipsRollback(t *testing.T) {
	testNginxConfig(t)
	client := &selfSignedClient{
		fakeNodeClient: &fakeNodeClient{createErr: errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)},
	}
	recorder := serveSelfSignedCreate(t, localDispatcher(t, client), selfSignedTestBody(t, nil), nil)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	require.Zero(t, client.updateCalls)
	require.Zero(t, client.deleteCalls)
}

// TestServeSelfSignedCreateValidationAnswers400 covers the controller-side
// validation the old handler applied before generating anything.
func TestServeSelfSignedCreateValidationAnswers400(t *testing.T) {
	testNginxConfig(t)
	tests := []struct {
		name     string
		body     []byte
		contains string
	}{
		{name: "missing name", body: selfSignedTestBody(t, map[string]any{"name": nil}), contains: "name is required"},
		{name: "missing SAN", body: selfSignedTestBody(t, map[string]any{
			"domains": nil, "ip_addresses": nil,
		}), contains: "at least one domain or IP address is required"},
		{name: "invalid key type", body: selfSignedTestBody(t, map[string]any{"key_type": "Ed25519"}), contains: "key_type"},
		{name: "negative validity", body: selfSignedTestBody(t, map[string]any{"validity_days": -1}), contains: "validity_days"},
		{name: "excessive validity", body: selfSignedTestBody(t, map[string]any{"validity_days": 3651}), contains: "validity_days"},
		{name: "invalid IP", body: selfSignedTestBody(t, map[string]any{"ip_addresses": []string{"not-an-ip"}}), contains: "invalid IP address"},
		{name: "invalid JSON", body: []byte("{"), contains: "request is invalid"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{}}
			recorder := serveSelfSignedCreate(t, localDispatcher(t, client), test.body, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), test.contains)
			require.Zero(t, client.createCalls)
			require.Zero(t, client.updateCalls)
		})
	}
}

// TestServeSelfSignedModify proves the re-issue flow: the stored record is read
// by legacy id, the existing paths and key type are reused, the PEM pair is
// regenerated, and the record update keeps the fields a self-signed
// modification does not own.
func TestServeSelfSignedModify(t *testing.T) {
	testNginxConfig(t)
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, filepath.Join(sslDir, "existing.example.com_7"))
	originalPEM, err := os.ReadFile(certPath)
	require.NoError(t, err)

	existing := sampleNodeCertificate(7)
	existing.AutoCert = model.AutoCertSelfSigned
	existing.SSLCertificatePath = certPath
	existing.SSLCertificateKeyPath = keyPath
	existing.Filename = "existing.conf"
	existing.KeyType = "EC256"
	existing.SyncNodeIDs = []uint64{5}
	existing.MustStaple = true
	existing.EnableCommonName = true
	existing.SelfSignedConfig = &nodeapi.SelfSignedConfig{
		IPAddresses:  []string{"10.0.0.1"},
		ValidityDays: 90,
	}

	var update nodeapi.CertificateWrite
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getResult: existing}}
	client.updateFn = func(_ uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		update = request
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte(request.SSLCertificate), 0o644))
		require.NoError(t, os.WriteFile(request.SSLCertificateKeyPath, []byte(request.SSLCertificateKey), 0o600))
		modified := existing
		modified.Name = request.Name
		modified.Domains = request.Domains
		modified.SyncNodeIDs = request.SyncNodeIDs
		modified.SelfSignedConfig = request.SelfSignedConfig
		return modified, nil
	}
	dispatcher := localDispatcher(t, client)
	synced := false
	dispatcher.syncReplicas = func(*model.Cert) error {
		synced = true
		return nil
	}

	recorder := serveSelfSignedModify(t, dispatcher, "7", selfSignedTestBody(t, map[string]any{
		"name":          "modified.example.com",
		"domains":       []string{"modified.example.com"},
		"ip_addresses":  []string{"127.0.0.2"},
		"validity_days": 30,
		"sync_node_ids": []uint64{5, 6},
	}), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// The record is loaded by its transitional legacy id.
	require.Equal(t, 1, client.getCalls)
	require.Equal(t, uint64(7), client.getID)
	require.Nil(t, client.getNode)
	require.Nil(t, client.getAgent)

	require.Equal(t, 1, client.updateCalls)
	require.Equal(t, uint64(7), client.updateID)
	require.Equal(t, "modified.example.com", update.Name)
	require.Equal(t, certPath, update.SSLCertificatePath)
	require.Equal(t, keyPath, update.SSLCertificateKeyPath)
	require.Equal(t, model.AutoCertSelfSigned, update.AutoCert)
	require.Equal(t, "EC256", update.KeyType)
	require.Equal(t, []uint64{5, 6}, update.SyncNodeIDs)
	require.NotNil(t, update.SelfSignedConfig)
	require.Equal(t, []string{"127.0.0.2"}, update.SelfSignedConfig.IPAddresses)
	require.Equal(t, 30, update.SelfSignedConfig.ValidityDays)
	// Fields the modification does not own survive the full-field node update.
	require.Equal(t, "existing.conf", update.Filename)
	require.True(t, update.MustStaple)
	require.True(t, update.EnableCommonName)

	// The PEM pair is regenerated for the new SANs, not copied from the file.
	require.Contains(t, update.SSLCertificate, "BEGIN CERTIFICATE")
	require.Contains(t, update.SSLCertificateKey, "BEGIN PRIVATE KEY")
	require.NotEqual(t, string(originalPEM), update.SSLCertificate)
	leaf := parseSelfSignedCertificate(t, update.SSLCertificate)
	require.Equal(t, []string{"modified.example.com"}, leaf.DNSNames)
	require.Len(t, leaf.IPAddresses, 1)
	require.Equal(t, "modified.example.com", leaf.Subject.CommonName)

	payload := decodeCertificate(t, recorder)
	require.Equal(t, uint64(7), payload.ID)
	require.Equal(t, certPath, payload.SSLCertificatePath)
	require.Equal(t, keyPath, payload.SSLCertificateKeyPath)
	require.Contains(t, payload.SSLCertificate, "BEGIN CERTIFICATE")
	require.NotNil(t, payload.SelfSignedConfig)
	require.Equal(t, []string{"127.0.0.2"}, payload.SelfSignedConfig.IPAddresses)
	require.Equal(t, 30, payload.SelfSignedConfig.ValidityDays)
	require.True(t, synced)
}

// TestServeSelfSignedModifyRejectsInvalidRecord pins the record checks: only a
// self-signed record with recorded paths can be re-issued.
func TestServeSelfSignedModifyRejectsInvalidRecord(t *testing.T) {
	testNginxConfig(t)
	notSelfSigned := sampleNodeCertificate(7)
	notSelfSigned.AutoCert = model.AutoCertEnabled
	notSelfSigned.SSLCertificatePath = filepath.Join(t.TempDir(), "other.pem")
	notSelfSigned.SSLCertificateKeyPath = filepath.Join(t.TempDir(), "other.key")
	missingPaths := sampleNodeCertificate(8)
	missingPaths.AutoCert = model.AutoCertSelfSigned
	missingPaths.SSLCertificatePath = ""
	missingPaths.SSLCertificateKeyPath = ""

	tests := []struct {
		name     string
		existing nodeapi.Certificate
		contains string
	}{
		{name: "not self-signed", existing: notSelfSigned, contains: "not a self-signed certificate"},
		{name: "missing paths", existing: missingPaths, contains: "certificate path is empty"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getResult: test.existing}}
			recorder := serveSelfSignedModify(t, localDispatcher(t, client), "7", selfSignedTestBody(t, nil), nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), test.contains)
			require.Zero(t, client.updateCalls)
		})
	}
}

// TestServeSelfSignedModifyValidationAnswers400 keeps the request validation of
// the modify route identical to the create route.
func TestServeSelfSignedModifyValidationAnswers400(t *testing.T) {
	testNginxConfig(t)
	missingSAN := sampleNodeCertificate(7)
	missingSAN.AutoCert = model.AutoCertSelfSigned
	missingSAN.SSLCertificatePath = filepath.Join(t.TempDir(), "a.pem")
	missingSAN.SSLCertificateKeyPath = filepath.Join(t.TempDir(), "a.key")
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getResult: missingSAN}}
	recorder := serveSelfSignedModify(t, localDispatcher(t, client), "7", selfSignedTestBody(t, map[string]any{
		"domains": nil, "ip_addresses": nil,
	}), nil)
	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "at least one domain or IP address is required")
	require.Zero(t, client.getCalls)
	require.Zero(t, client.updateCalls)
}

// TestServeSelfSignedModifyInvalidIDAnswers400 pins the id guard before any
// node action runs.
func TestServeSelfSignedModifyInvalidIDAnswers400(t *testing.T) {
	testNginxConfig(t)
	for _, id := range []string{"0", "not-a-number"} {
		t.Run(id, func(t *testing.T) {
			client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{}}
			recorder := serveSelfSignedModify(t, localDispatcher(t, client), id, selfSignedTestBody(t, nil), nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Zero(t, client.getCalls)
			require.Zero(t, client.updateCalls)
		})
	}
}

// TestServeSelfSignedRejectsRuntimeNode pins the local-node scope: a runtime
// node cannot write the controller certificate files and answers 400 before any
// node action runs.
func TestServeSelfSignedRejectsRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	node := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{}}
	dispatcher := runtimeDispatcher(t, client, node)

	createResponse := serveSelfSignedCreate(t, dispatcher, selfSignedTestBody(t, nil), node)
	require.Equal(t, http.StatusBadRequest, createResponse.Code, createResponse.Body.String())
	require.Contains(t, createResponse.Body.String(), "only available on the local node")
	require.Zero(t, client.createCalls)
	require.Zero(t, client.updateCalls)

	modifyResponse := serveSelfSignedModify(t, dispatcher, "7", selfSignedTestBody(t, nil), node)
	require.Equal(t, http.StatusBadRequest, modifyResponse.Code, modifyResponse.Body.String())
	require.Contains(t, modifyResponse.Body.String(), "only available on the local node")
	require.Zero(t, client.getCalls)
	require.Zero(t, client.updateCalls)
}

// TestServeSelfSignedModuleUnavailableAnswers409 maps every adapter failure to
// the strict 409 that names the cert-store-node module.
func TestServeSelfSignedModuleUnavailableAnswers409(t *testing.T) {
	testNginxConfig(t)
	unavailable := errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)
	existing := sampleNodeCertificate(7)
	existing.AutoCert = model.AutoCertSelfSigned
	existing.SSLCertificatePath = filepath.Join(t.TempDir(), "existing.pem")
	existing.SSLCertificateKeyPath = filepath.Join(t.TempDir(), "existing.key")

	t.Run("create", func(t *testing.T) {
		client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{createErr: unavailable}}
		recorder := serveSelfSignedCreate(t, localDispatcher(t, client), selfSignedTestBody(t, nil), nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})

	t.Run("modify lookup", func(t *testing.T) {
		client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{getErr: unavailable}}
		recorder := serveSelfSignedModify(t, localDispatcher(t, client), "7", selfSignedTestBody(t, nil), nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
		require.Zero(t, client.updateCalls)
	})

	t.Run("modify update", func(t *testing.T) {
		client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{
			getResult: existing,
			updateErr: unavailable,
		}}
		recorder := serveSelfSignedModify(t, localDispatcher(t, client), "7", selfSignedTestBody(t, nil), nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
		require.Zero(t, client.deleteCalls, "a modification must not delete the record")
	})
}

// TestServeSelfSignedModifyNotFoundAnswers404 keeps the missing-record mapping
// of the read and write handlers.
func TestServeSelfSignedModifyNotFoundAnswers404(t *testing.T) {
	testNginxConfig(t)
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{
		getErr: fmt.Errorf("%w: legacy id 7 on node 0", nodeapi.ErrNotFound),
	}}
	recorder := serveSelfSignedModify(t, localDispatcher(t, client), "7", selfSignedTestBody(t, nil), nil)
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "certificate not found")
	require.Zero(t, client.updateCalls)
}

// TestServeSelfSignedDecodeFailureAnswers500 keeps a malformed node answer
// distinguishable from an unavailable module.
func TestServeSelfSignedDecodeFailureAnswers500(t *testing.T) {
	testNginxConfig(t)
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{
		createErr: errors.New("decode certificate create of node 0: unexpected end of JSON input"),
	}}
	recorder := serveSelfSignedCreate(t, localDispatcher(t, client), selfSignedTestBody(t, nil), nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
}

// TestPackageSelfSignedHandlersUseTheDefaultDispatcher keeps the package entry
// points wired to the process-wide dispatcher.
func TestPackageSelfSignedHandlersUseTheDefaultDispatcher(t *testing.T) {
	testNginxConfig(t)
	original := defaultDispatcher
	t.Cleanup(func() {
		defaultDispatcher = original
	})
	client := &selfSignedClient{fakeNodeClient: &fakeNodeClient{}}
	client.createFn = func(request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		return selfSignedRecord(71, request), nil
	}
	client.updateFn = func(id uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
		require.NoError(t, os.MkdirAll(filepath.Dir(request.SSLCertificatePath), 0o755))
		require.NoError(t, os.WriteFile(request.SSLCertificatePath, []byte(request.SSLCertificate), 0o644))
		require.NoError(t, os.WriteFile(request.SSLCertificateKeyPath, []byte(request.SSLCertificateKey), 0o600))
		return selfSignedRecord(id, request), nil
	}
	dispatcher := localDispatcher(t, client)
	dispatcher.syncReplicas = func(*model.Cert) error { return nil }
	defaultDispatcher = dispatcher

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/self_signed_cert", bytes.NewReader(selfSignedTestBody(t, nil)))
	context.Request.Header.Set("Content-Type", "application/json")
	ServeSelfSignedCreate(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.createCalls)
	require.Equal(t, 1, client.updateCalls)
}

func TestBuildSelfSignedOptionsDomainsOnly(t *testing.T) {
	body := selfSignedBody{Name: "smoke", Domains: []string{"smoke.example.com", "www.example.com"}, KeyType: "P256"}
	options, failure := buildSelfSignedOptions(body)
	if failure != "" {
		t.Fatalf("unexpected validation failure: %s", failure)
	}
	if options.CommonName != "smoke.example.com" {
		t.Fatalf("common name = %q, want the first domain", options.CommonName)
	}
	if len(options.IPAddresses) != 0 {
		t.Fatalf("ip addresses = %v, want none", options.IPAddresses)
	}
	if len(options.DNSNames) != 2 {
		t.Fatalf("dns names = %v, want two", options.DNSNames)
	}
}

func TestBuildSelfSignedOptionsIPsOnly(t *testing.T) {
	body := selfSignedBody{Name: "smoke", IPAddresses: []string{"127.0.0.2"}, KeyType: "P256"}
	options, failure := buildSelfSignedOptions(body)
	if failure != "" {
		t.Fatalf("unexpected validation failure: %s", failure)
	}
	if options.CommonName != "127.0.0.2" {
		t.Fatalf("common name = %q, want the first IP", options.CommonName)
	}
}
