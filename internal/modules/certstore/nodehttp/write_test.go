package nodehttp

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// writeTestCertificatePair writes a self-signed certificate and its PKCS#8
// private key below dir and returns both paths.
func writeTestCertificatePair(t *testing.T, dir string) (string, string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "written.example.com"},
		DNSNames:              []string{"written.example.com"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	certPath := filepath.Join(dir, "written.pem")
	keyPath := filepath.Join(dir, "written.key")
	require.NoError(t, os.WriteFile(certPath,
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644))
	require.NoError(t, os.WriteFile(keyPath,
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600))
	return certPath, keyPath
}

// writeTestBody builds a valid write body for the configured nginx directory.
// A nil override removes the key, which exercises the missing-field validation.
func writeTestBody(t *testing.T, overrides map[string]any) []byte {
	t.Helper()
	sslDir := nginx.GetConfPath("ssl")
	body := map[string]any{
		"name":                     "written.example.com",
		"domains":                  []string{"written.example.com"},
		"filename":                 "written.conf",
		"ssl_certificate_path":     filepath.Join(sslDir, "written.pem"),
		"ssl_certificate_key_path": filepath.Join(sslDir, "written.key"),
		"auto_cert":                1,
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

func serveCreate(t *testing.T, dispatcher *Dispatcher, body []byte, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/certs", bytes.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeCreate(context)
	return recorder
}

func serveUpdate(t *testing.T, dispatcher *Dispatcher, id string, body []byte, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/certs/"+id, bytes.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Params = gin.Params{{Key: "id", Value: id}}
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeUpdate(context)
	return recorder
}

func TestServeCreateLocalNode(t *testing.T) {
	testNginxConfig(t)
	confDir := filepath.Clean(nginx.GetConfPath())
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	certPath, keyPath := writeTestCertificatePair(t, sslDir)

	client := &fakeNodeClient{createResult: sampleNodeCertificate(21)}
	client.createResult.SSLCertificatePath = certPath
	client.createResult.SSLCertificateKeyPath = keyPath
	client.createResult.Filename = "written.conf"
	client.createResult.AutoCert = model.AutoCertDisabled
	dispatcher := localDispatcher(t, client)
	var synced *model.Cert
	dispatcher.syncReplicas = func(certModel *model.Cert) error {
		synced = certModel
		return nil
	}

	recorder := serveCreate(t, dispatcher, writeTestBody(t, nil), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	require.Equal(t, 1, client.createCalls)
	require.Nil(t, client.createNode)
	require.Nil(t, client.createAgent)
	require.Equal(t, []string{confDir, sslDir}, client.createRequest.AllowedRoots)
	require.Equal(t, uint64(0), client.createRequest.IssueNodeID)
	require.Equal(t, "written.example.com", client.createRequest.Name)
	require.Equal(t, certPath, client.createRequest.SSLCertificatePath)
	require.Equal(t, "written.conf", client.createRequest.Filename)
	require.Equal(t, 1, client.createRequest.AutoCert)

	// The local full core runs the shared transformer, so the response keeps the
	// file-backed fields of the old handler.
	payload := decodeCertificate(t, recorder)
	require.Equal(t, uint64(21), payload.ID)
	require.Contains(t, payload.SSLCertificate, "BEGIN CERTIFICATE")
	require.Contains(t, payload.SSLCertificateKey, "BEGIN PRIVATE KEY")
	require.NotNil(t, payload.CertificateInfo)
	require.Equal(t, "not_applicable", payload.DeploymentStatus.State)

	// The transitional replica sync runs for the local full core only.
	require.NotNil(t, synced)
	require.Equal(t, uint64(21), synced.ID)
	require.Equal(t, client.createResult.SyncNodeIDs, synced.SyncNodeIds)
}

func TestServeCreateRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	node := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client := &fakeNodeClient{createResult: sampleNodeCertificate(22)}
	dispatcher := runtimeDispatcher(t, client, node)
	dispatcher.syncReplicas = func(*model.Cert) error {
		t.Fatal("a runtime node write must not sync controller replicas")
		return nil
	}

	recorder := serveCreate(t, dispatcher, writeTestBody(t, nil), node)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.createCalls)
	require.Same(t, node, client.createNode)
	require.Same(t, testAgentClient, client.createAgent)
	require.Equal(t, node.ID, client.createRequest.IssueNodeID)
	require.NotEmpty(t, client.createRequest.AllowedRoots)

	// A runtime node cannot read the controller filesystem, so the response
	// carries the record fields only and never the private key or file extras.
	payload := decodeCertificate(t, recorder)
	require.Equal(t, uint64(22), payload.ID)
	require.Empty(t, payload.SSLCertificate)
	require.Empty(t, payload.SSLCertificateKey)
	require.Nil(t, payload.CertificateInfo)
	require.Nil(t, payload.UsedBy)
	require.NotContains(t, recorder.Body.String(), `"ssl_certificate_key":`)
	require.NotContains(t, recorder.Body.String(), `"certificate_info":`)
	require.NotContains(t, recorder.Body.String(), `"used_by":`)
}

func TestServeUpdateLocalNode(t *testing.T) {
	testNginxConfig(t)
	certPath, keyPath := writeTestCertificatePair(t, nginx.GetConfPath("ssl"))
	client := &fakeNodeClient{updateResult: sampleNodeCertificate(9)}
	client.updateResult.SSLCertificatePath = certPath
	client.updateResult.SSLCertificateKeyPath = keyPath
	client.updateResult.Filename = "written.conf"
	dispatcher := localDispatcher(t, client)
	synced := false
	dispatcher.syncReplicas = func(*model.Cert) error {
		synced = true
		return nil
	}

	recorder := serveUpdate(t, dispatcher, "9", writeTestBody(t, map[string]any{
		"filename": "renamed.conf",
	}), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.updateCalls)
	require.Equal(t, uint64(9), client.updateID)
	require.Nil(t, client.updateNode)
	require.Equal(t, uint64(0), client.updateRequest.IssueNodeID)
	require.Equal(t, "renamed.conf", client.updateRequest.Filename)
	require.True(t, synced)

	payload := decodeCertificate(t, recorder)
	require.Equal(t, uint64(9), payload.ID)
	require.Contains(t, payload.SSLCertificate, "BEGIN CERTIFICATE")
}

func TestServeUpdateInvalidIDAnswers400(t *testing.T) {
	testNginxConfig(t)
	for _, id := range []string{"0", "not-a-number"} {
		t.Run(id, func(t *testing.T) {
			client := &fakeNodeClient{}
			recorder := serveUpdate(t, localDispatcher(t, client), id, writeTestBody(t, nil), nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Equal(t, 0, client.updateCalls)
		})
	}
}

func TestServeWriteValidationAnswers400(t *testing.T) {
	testNginxConfig(t)
	tests := []struct {
		name string
		body []byte
	}{
		{name: "invalid JSON", body: []byte("{")},
		{name: "missing certificate path", body: writeTestBody(t, map[string]any{"ssl_certificate_path": nil})},
		{name: "missing key path", body: writeTestBody(t, map[string]any{"ssl_certificate_key_path": nil})},
		{name: "relative certificate path", body: writeTestBody(t, map[string]any{"ssl_certificate_path": "relative.pem"})},
		{name: "relative key path", body: writeTestBody(t, map[string]any{"ssl_certificate_key_path": "relative.key"})},
		{name: "same paths", body: writeTestBody(t, map[string]any{
			"ssl_certificate_key_path": nginx.GetConfPath("ssl") + "/written.pem",
		})},
		{name: "invalid challenge method", body: writeTestBody(t, map[string]any{"challenge_method": "tlsalpn01"})},
		{name: "invalid key type", body: writeTestBody(t, map[string]any{"key_type": "Ed25519"})},
		{name: "certificate without key", body: writeTestBody(t, map[string]any{"ssl_certificate": "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"})},
		{name: "key without certificate", body: writeTestBody(t, map[string]any{"ssl_certificate_key": "-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----"})},
		{name: "invalid certificate PEM", body: writeTestBody(t, map[string]any{
			"ssl_certificate":     "not a certificate",
			"ssl_certificate_key": "-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----",
		})},
		{name: "invalid key PEM", body: writeTestBody(t, map[string]any{
			"ssl_certificate":     "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
			"ssl_certificate_key": "not a private key",
		})},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeNodeClient{}
			recorder := serveCreate(t, localDispatcher(t, client), test.body, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Equal(t, 0, client.createCalls)
		})
	}
}

func TestServeWriteNormalizesKeyType(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{createResult: sampleNodeCertificate(23)}
	dispatcher := localDispatcher(t, client)
	dispatcher.syncReplicas = func(*model.Cert) error { return nil }
	recorder := serveCreate(t, dispatcher, writeTestBody(t, map[string]any{
		"key_type": "P256",
	}), nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "EC256", client.createRequest.KeyType)
}

func TestServeWriteModuleUnavailableAnswers409(t *testing.T) {
	testNginxConfig(t)
	unavailable := errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)

	t.Run("create", func(t *testing.T) {
		client := &fakeNodeClient{createErr: unavailable}
		recorder := serveCreate(t, localDispatcher(t, client), writeTestBody(t, nil), nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})

	t.Run("update", func(t *testing.T) {
		client := &fakeNodeClient{updateErr: unavailable}
		recorder := serveUpdate(t, localDispatcher(t, client), "5", writeTestBody(t, nil), nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})
}

func TestServeUpdateNotFoundAnswers404(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{updateErr: fmt.Errorf("%w: legacy id 5 on node 0", nodeapi.ErrNotFound)}
	recorder := serveUpdate(t, localDispatcher(t, client), "5", writeTestBody(t, nil), nil)
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "certificate not found")
}

func TestServeWriteDecodeFailureAnswers500(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{createErr: errors.New("decode certificate create of node 0: unexpected end of JSON input")}
	recorder := serveCreate(t, localDispatcher(t, client), writeTestBody(t, nil), nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
}

func TestPackageServeCreateUsesTheDefaultDispatcher(t *testing.T) {
	testNginxConfig(t)
	original := defaultDispatcher
	t.Cleanup(func() {
		defaultDispatcher = original
	})
	client := &fakeNodeClient{createResult: sampleNodeCertificate(25)}
	dispatcher := localDispatcher(t, client)
	dispatcher.syncReplicas = func(*model.Cert) error { return nil }
	defaultDispatcher = dispatcher

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/certs", bytes.NewReader(writeTestBody(t, nil)))
	context.Request.Header.Set("Content-Type", "application/json")
	ServeCreate(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.createCalls)
}
