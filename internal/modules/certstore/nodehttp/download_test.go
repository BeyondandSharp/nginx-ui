package nodehttp

import (
	"archive/zip"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/audit"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	pkcs12 "software.sslmate.com/src/go-pkcs12"
)

// newNodeDownloadPair returns a self-signed certificate and its PKCS#8 private
// key for the download handler tests.
func newNodeDownloadPair(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "example.com"},
		DNSNames:              []string{"example.com"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

// readDownloadZip returns the entries of a zip download.
func readDownloadZip(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	files := make(map[string][]byte, len(reader.File))
	for _, file := range reader.File {
		rc, err := file.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(rc)
		_ = rc.Close()
		require.NoError(t, err)
		files[file.Name] = content
	}
	return files
}

// serveDownload runs one download request and returns the response together
// with the Gin context so the audit markers can be asserted.
func serveDownload(t *testing.T, dispatcher *Dispatcher, id, body string, node *model.Node) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/certs/"+id+"/download", strings.NewReader(body))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Params = gin.Params{{Key: "id", Value: id}}
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeDownload(context)
	return recorder, context
}

// downloadClient returns a fake client for one successful export.
func downloadClient(t *testing.T, id uint64) (*fakeNodeClient, []byte, []byte) {
	t.Helper()
	certPEM, keyPEM := newNodeDownloadPair(t)
	return &fakeNodeClient{
		getResult:     sampleNodeCertificate(id),
		exportCertPEM: string(certPEM),
		exportKeyPEM:  string(keyPEM),
	}, certPEM, keyPEM
}

func TestServeDownloadCertificate(t *testing.T) {
	client, certPEM, _ := downloadClient(t, 9)
	recorder, context := serveDownload(t, localDispatcher(t, client), "9", `{"format":"crt"}`, nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "application/x-x509-ca-cert", recorder.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="example.com.crt"`, recorder.Header().Get("Content-Disposition"))
	require.Equal(t, certPEM, recorder.Body.Bytes())

	require.Equal(t, 1, client.getCalls)
	require.Equal(t, 1, client.exportCalls)
	require.Equal(t, uint64(9), client.getID)
	require.Equal(t, uint64(9), client.exportID)
	require.Nil(t, client.getNode)
	require.Nil(t, client.exportAgent)

	// The response carries private key material for the key/pfx/zip formats and
	// the password travels in the request, so both audit markers are set.
	require.True(t, audit.IsSensitiveResponse(context))
	require.True(t, audit.IsSensitiveRequest(context))
}

func TestServeDownloadKey(t *testing.T) {
	client, _, keyPEM := downloadClient(t, 9)
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"key"}`, nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "application/x-pem-file", recorder.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="example.com.key"`, recorder.Header().Get("Content-Disposition"))
	require.Equal(t, keyPEM, recorder.Body.Bytes())
}

func TestServeDownloadPFX(t *testing.T) {
	client, _, _ := downloadClient(t, 9)
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"pfx","pfx_password":"secret"}`, nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "application/x-pkcs12", recorder.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="example.com.pfx"`, recorder.Header().Get("Content-Disposition"))

	_, leaf, _, err := pkcs12.DecodeChain(recorder.Body.Bytes(), "secret")
	require.NoError(t, err)
	require.Equal(t, "example.com", leaf.Subject.CommonName)
}

func TestServeDownloadZip(t *testing.T) {
	client, certPEM, keyPEM := downloadClient(t, 9)
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"zip"}`, nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, "application/zip", recorder.Header().Get("Content-Type"))
	require.Equal(t, `attachment; filename="example.com.zip"`, recorder.Header().Get("Content-Disposition"))

	// Without a formats list the archive keeps the controller default of the
	// certificate and the private key.
	files := readDownloadZip(t, recorder.Body.Bytes())
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	require.Equal(t, []string{"example.com.crt", "example.com.key"}, names)
	require.Equal(t, certPEM, files["example.com.crt"])
	require.Equal(t, keyPEM, files["example.com.key"])
}

func TestServeDownloadZipSelectedFormats(t *testing.T) {
	client, _, _ := downloadClient(t, 9)
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9",
		`{"format":"zip","formats":["crt","pfx","crt"],"pfx_password":"secret"}`, nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	files := readDownloadZip(t, recorder.Body.Bytes())
	require.Len(t, files, 2)
	require.Contains(t, files, "example.com.crt")
	require.Contains(t, files, "example.com.pfx")
}

func TestServeDownloadRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	node := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client, certPEM, _ := downloadClient(t, 11)
	recorder, _ := serveDownload(t, runtimeDispatcher(t, client, node), "11", `{"format":"crt"}`, node)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, certPEM, recorder.Body.Bytes())
	require.Same(t, node, client.getNode)
	require.Same(t, node, client.exportNode)
	require.Same(t, testAgentClient, client.getAgent)
	require.Same(t, testAgentClient, client.exportAgent)
}

func TestServeDownloadInvalidID(t *testing.T) {
	for _, id := range []string{"0", "not-a-number"} {
		t.Run(id, func(t *testing.T) {
			client := &fakeNodeClient{}
			recorder, _ := serveDownload(t, localDispatcher(t, client), id, `{"format":"crt"}`, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Equal(t, 0, client.getCalls)
			require.Equal(t, 0, client.exportCalls)
		})
	}
}

func TestServeDownloadInvalidRequest(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "empty body", body: "", want: "invalid"},
		{name: "missing format", body: `{}`, want: "unsupported download format"},
		{name: "unknown format", body: `{"format":"pem"}`, want: "unsupported download format"},
		{name: "zip entry of zip", body: `{"format":"zip","formats":["crt","zip"]}`, want: "unsupported zip entry format"},
		{name: "unknown zip entry", body: `{"format":"zip","formats":["exe"]}`, want: "unsupported zip entry format"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeNodeClient{}
			recorder, _ := serveDownload(t, localDispatcher(t, client), "9", test.body, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Contains(t, recorder.Body.String(), test.want)
			require.Equal(t, 0, client.getCalls)
			require.Equal(t, 0, client.exportCalls)
		})
	}
}

func TestServeDownloadNotFound(t *testing.T) {
	client := &fakeNodeClient{getErr: fmt.Errorf("%w: legacy id 9 on node 0", nodeapi.ErrNotFound)}
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"crt"}`, nil)
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "certificate not found")
	require.Equal(t, 0, client.exportCalls)
}

func TestServeDownloadModuleUnavailable(t *testing.T) {
	unavailable := errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)
	client := &fakeNodeClient{getErr: unavailable}
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"crt"}`, nil)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	require.Equal(t, 0, client.exportCalls)
}

func TestServeDownloadExportFailure(t *testing.T) {
	client, _, _ := downloadClient(t, 9)
	client.exportCertPEM = ""
	client.exportKeyPEM = ""
	client.exportErr = errors.New(`read recorded ssl_certificate_path "/etc/nginx/ssl/example.pem": no such file or directory`)
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"crt"}`, nil)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "ssl_certificate_path")
	require.NotContains(t, recorder.Body.String(), "BEGIN CERTIFICATE")
}

func TestServeDownloadEncodeFailure(t *testing.T) {
	client := &fakeNodeClient{
		getResult:     sampleNodeCertificate(9),
		exportCertPEM: "not a certificate",
		exportKeyPEM:  "not a key",
	}
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"pfx"}`, nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "encode the certificate download")
}

func TestServeDownloadUsesContextIDFallback(t *testing.T) {
	client, certPEM, _ := downloadClient(t, 15)
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/certs/not-a-number/download",
		strings.NewReader(`{"format":"crt"}`))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Params = gin.Params{{Key: "id", Value: "not-a-number"}}
	context.Set("id", uint64(15))
	localDispatcher(t, client).ServeDownload(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, certPEM, recorder.Body.Bytes())
	require.Equal(t, uint64(15), client.getID)
	require.Equal(t, uint64(15), client.exportID)
}

func TestPackageServeDownloadUsesTheDefaultDispatcher(t *testing.T) {
	original := defaultDispatcher
	t.Cleanup(func() {
		defaultDispatcher = original
	})
	client, certPEM, _ := downloadClient(t, 3)
	defaultDispatcher = localDispatcher(t, client)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodPost, "/api/certs/3/download", strings.NewReader(`{"format":"crt"}`))
	context.Request.Header.Set("Content-Type", "application/json")
	context.Params = gin.Params{{Key: "id", Value: "3"}}
	ServeDownload(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, certPEM, recorder.Body.Bytes())
}

// TestServeDownloadDecodeFailureAnswers500 keeps a malformed node export answer
// distinguishable from an unavailable module.
func TestServeDownloadDecodeFailureAnswers500(t *testing.T) {
	client, _, _ := downloadClient(t, 9)
	client.exportErr = errors.New("decode certificate export 9 of node 0: unexpected end of JSON input")
	recorder, _ := serveDownload(t, localDispatcher(t, client), "9", `{"format":"crt"}`, nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
}
