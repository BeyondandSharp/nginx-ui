package nodehttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeapi"
	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/0xJacky/Nginx-UI/internal/nodecontext"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	cosyModel "github.com/uozi-tech/cosy/model"
	cosySettings "github.com/uozi-tech/cosy/settings"
)

// testAgentClient is the agent client the fake NewClient seam returns. The
// handlers only pass it through, so a zero value is enough to assert identity.
var testAgentClient = &agentclient.Client{}

// fakeNodeClient records the node and client handed to the adapter and returns
// canned answers, so the handlers can run without a module or an agent.
type fakeNodeClient struct {
	listResult  nodeapi.ListResult
	listErr     error
	listCalls   int
	listNode    *model.Node
	listAgent   *agentclient.Client
	listOptions nodeapi.Options

	getResult nodeapi.Certificate
	getErr    error
	getCalls  int
	getNode   *model.Node
	getAgent  *agentclient.Client
	getID     uint64

	exportCertPEM string
	exportKeyPEM  string
	exportErr     error
	exportCalls   int
	exportNode    *model.Node
	exportAgent   *agentclient.Client
	exportID      uint64

	deleteResult nodeapi.DeleteResult
	deleteErr    error
	deleteCalls  int
	deleteNode   *model.Node
	deleteAgent  *agentclient.Client
	deleteID     uint64
	deleteRoots  []string

	createResult  nodeapi.Certificate
	createErr     error
	createCalls   int
	createNode    *model.Node
	createAgent   *agentclient.Client
	createRequest nodeapi.CertificateWrite

	getByPathResult nodeapi.Certificate
	getByPathErr    error
	getByPathCalls  int
	getByPathNode   *model.Node
	getByPathAgent  *agentclient.Client
	getByPathPath   string

	updateResult  nodeapi.Certificate
	updateErr     error
	updateCalls   int
	updateNode    *model.Node
	updateAgent   *agentclient.Client
	updateID      uint64
	updateRequest nodeapi.CertificateWrite
}

func (f *fakeNodeClient) List(_ context.Context, node *model.Node, client *agentclient.Client, options nodeapi.Options) (nodeapi.ListResult, error) {
	f.listCalls++
	f.listNode = node
	f.listAgent = client
	f.listOptions = options
	return f.listResult, f.listErr
}

func (f *fakeNodeClient) Get(_ context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (nodeapi.Certificate, error) {
	f.getCalls++
	f.getNode = node
	f.getAgent = client
	f.getID = legacyID
	return f.getResult, f.getErr
}

func (f *fakeNodeClient) Export(_ context.Context, node *model.Node, client *agentclient.Client, legacyID uint64) (string, string, error) {
	f.exportCalls++
	f.exportNode = node
	f.exportAgent = client
	f.exportID = legacyID
	return f.exportCertPEM, f.exportKeyPEM, f.exportErr
}

func (f *fakeNodeClient) Delete(_ context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, allowedRoots []string) (nodeapi.DeleteResult, error) {
	f.deleteCalls++
	f.deleteNode = node
	f.deleteAgent = client
	f.deleteID = legacyID
	f.deleteRoots = allowedRoots
	return f.deleteResult, f.deleteErr
}

func (f *fakeNodeClient) GetByPath(_ context.Context, node *model.Node, client *agentclient.Client, path string) (nodeapi.Certificate, error) {
	f.getByPathCalls++
	f.getByPathNode = node
	f.getByPathAgent = client
	f.getByPathPath = path
	return f.getByPathResult, f.getByPathErr
}

func (f *fakeNodeClient) Create(_ context.Context, node *model.Node, client *agentclient.Client, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
	f.createCalls++
	f.createNode = node
	f.createAgent = client
	f.createRequest = request
	return f.createResult, f.createErr
}

func (f *fakeNodeClient) Update(_ context.Context, node *model.Node, client *agentclient.Client, legacyID uint64, request nodeapi.CertificateWrite) (nodeapi.Certificate, error) {
	f.updateCalls++
	f.updateNode = node
	f.updateAgent = client
	f.updateID = legacyID
	f.updateRequest = request
	return f.updateResult, f.updateErr
}

// testNginxConfig points the nginx helpers at an empty temporary directory so
// the transformer and the usage scan never inspect the host installation.
func testNginxConfig(t *testing.T) {
	t.Helper()
	original := settings.NginxSettings.ConfigDir
	settings.NginxSettings.ConfigDir = t.TempDir()
	t.Cleanup(func() {
		settings.NginxSettings.ConfigDir = original
	})
}

// localDispatcher returns a dispatcher whose LoadNode seam fails the test if a
// local request ever tries to resolve a runtime node.
func localDispatcher(t *testing.T, client Client) *Dispatcher {
	t.Helper()
	return NewDispatcher(Dependencies{
		Client: client,
		LoadNode: func(id uint64) (*model.Node, error) {
			t.Fatalf("LoadNode(%d) called for a local request", id)
			return nil, nil
		},
		NewClient: func(node *model.Node) (*agentclient.Client, error) {
			t.Fatalf("NewClient called for a local request: %+v", node)
			return nil, nil
		},
	})
}

// runtimeDispatcher returns a dispatcher that records the runtime node
// resolution and returns the node it must produce.
func runtimeDispatcher(t *testing.T, client Client, node *model.Node) *Dispatcher {
	t.Helper()
	return NewDispatcher(Dependencies{
		Client: client,
		LoadNode: func(id uint64) (*model.Node, error) {
			require.Equal(t, node.ID, id)
			return node, nil
		},
		NewClient: func(resolved *model.Node) (*agentclient.Client, error) {
			require.Same(t, node, resolved)
			return testAgentClient, nil
		},
	})
}

func serveList(t *testing.T, dispatcher *Dispatcher, rawQuery string, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/certs"+rawQuery, nil)
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeList(context)
	return recorder
}

func serveGet(t *testing.T, dispatcher *Dispatcher, id string, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/certs/"+id, nil)
	context.Params = gin.Params{{Key: "id", Value: id}}
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeGet(context)
	return recorder
}

func serveDelete(t *testing.T, dispatcher *Dispatcher, id string, node *model.Node) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodDelete, "/api/certs/"+id, nil)
	context.Params = gin.Params{{Key: "id", Value: id}}
	if node != nil {
		nodecontext.Set(context, node)
	}
	dispatcher.ServeDelete(context)
	return recorder
}

// apiCertificate is the decoded HTTP shape the handlers write. It names every
// field the adapter and the transformer are expected to fill.
type apiCertificate struct {
	ID                    uint64     `json:"id"`
	Name                  string     `json:"name"`
	Domains               []string   `json:"domains"`
	Filename              string     `json:"filename"`
	SSLCertificatePath    string     `json:"ssl_certificate_path"`
	SSLCertificateKeyPath string     `json:"ssl_certificate_key_path"`
	Fingerprint           string     `json:"fingerprint"`
	AutoCert              int        `json:"auto_cert"`
	ChallengeMethod       string     `json:"challenge_method"`
	Profile               string     `json:"profile"`
	DNSCredentialID       uint64     `json:"dns_credential_id"`
	ACMEUserID            uint64     `json:"acme_user_id"`
	KeyType               string     `json:"key_type"`
	SyncNodeIDs           []uint64   `json:"sync_node_ids"`
	IssueNodeID           uint64     `json:"issue_node_id"`
	MustStaple            bool       `json:"must_staple"`
	EnableCommonName      bool       `json:"enable_common_name"`
	RevokeOld             bool       `json:"revoke_old"`
	Status                string     `json:"status"`
	LastError             string     `json:"last_error"`
	LastAttemptAt         *time.Time `json:"last_attempt_at"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
	SelfSignedConfig      *struct {
		IPAddresses  []string `json:"ip_addresses"`
		ValidityDays int      `json:"validity_days"`
	} `json:"self_signed_config"`
	SSLCertificate    string `json:"ssl_certificate"`
	SSLCertificateKey string `json:"ssl_certificate_key"`
	CertificateInfo   any    `json:"certificate_info"`
	DeploymentStatus  struct {
		State string `json:"state"`
	} `json:"deployment_status"`
	UsedBy []any `json:"used_by"`
}

type apiCertificateList struct {
	Data       []apiCertificate     `json:"data"`
	Pagination cosyModel.Pagination `json:"pagination"`
}

func decodeCertificateList(t *testing.T, recorder *httptest.ResponseRecorder) apiCertificateList {
	t.Helper()
	var payload apiCertificateList
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload), recorder.Body.String())
	return payload
}

func decodeCertificate(t *testing.T, recorder *httptest.ResponseRecorder) apiCertificate {
	t.Helper()
	var payload apiCertificate
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &payload), recorder.Body.String())
	return payload
}

// sampleNodeCertificate builds one fully populated node view so the mapping of
// every field can be asserted.
func sampleNodeCertificate(id uint64) nodeapi.Certificate {
	attempt := time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)
	created := time.Date(2026, 5, 1, 2, 3, 4, 0, time.UTC)
	updated := time.Date(2026, 5, 2, 3, 4, 5, 0, time.UTC)
	return nodeapi.Certificate{
		ID:                    id,
		LegacyID:              id,
		UID:                   "uid-" + fmt.Sprint(id),
		NodeKey:               "0",
		Name:                  "example.com",
		Domains:               []string{"example.com", "www.example.com"},
		Filename:              "example.conf",
		SSLCertificatePath:    "/etc/nginx/ssl/example.pem",
		SSLCertificateKeyPath: "/etc/nginx/ssl/example.key",
		Fingerprint:           "AA:BB:CC",
		AutoCert:              model.AutoCertSync,
		ChallengeMethod:       "http01",
		Profile:               "shortlived",
		DNSCredentialID:       4,
		ACMEUserID:            5,
		KeyType:               "P256",
		SyncNodeIDs:           []uint64{2, 3},
		IssueNodeID:           3,
		MustStaple:            true,
		EnableCommonName:      true,
		RevokeOld:             true,
		SelfSignedConfig: &nodeapi.SelfSignedConfig{
			IPAddresses:  []string{"127.0.0.1"},
			ValidityDays: 30,
		},
		Status:        "success",
		LastError:     "",
		LastAttemptAt: &attempt,
		CreatedAt:     created,
		UpdatedAt:     updated,
	}
}

func requireSampleCertificate(t *testing.T, certificate apiCertificate, id uint64) {
	t.Helper()
	require.Equal(t, id, certificate.ID)
	require.Equal(t, "example.com", certificate.Name)
	require.Equal(t, []string{"example.com", "www.example.com"}, certificate.Domains)
	require.Equal(t, "example.conf", certificate.Filename)
	require.Equal(t, "/etc/nginx/ssl/example.pem", certificate.SSLCertificatePath)
	require.Equal(t, "/etc/nginx/ssl/example.key", certificate.SSLCertificateKeyPath)
	require.Equal(t, "AA:BB:CC", certificate.Fingerprint)
	require.Equal(t, model.AutoCertSync, certificate.AutoCert)
	require.Equal(t, "http01", certificate.ChallengeMethod)
	require.Equal(t, "shortlived", certificate.Profile)
	require.Equal(t, uint64(4), certificate.DNSCredentialID)
	require.Equal(t, uint64(5), certificate.ACMEUserID)
	require.Equal(t, "P256", certificate.KeyType)
	require.Equal(t, []uint64{2, 3}, certificate.SyncNodeIDs)
	require.Equal(t, uint64(3), certificate.IssueNodeID)
	require.True(t, certificate.MustStaple)
	require.True(t, certificate.EnableCommonName)
	require.True(t, certificate.RevokeOld)
	require.Equal(t, "success", certificate.Status)
	require.NotNil(t, certificate.LastAttemptAt)
	require.True(t, certificate.LastAttemptAt.Equal(time.Date(2026, 5, 4, 3, 2, 1, 0, time.UTC)))
	require.True(t, certificate.CreatedAt.Equal(time.Date(2026, 5, 1, 2, 3, 4, 0, time.UTC)))
	require.True(t, certificate.UpdatedAt.Equal(time.Date(2026, 5, 2, 3, 4, 5, 0, time.UTC)))
	require.NotNil(t, certificate.SelfSignedConfig)
	require.Equal(t, []string{"127.0.0.1"}, certificate.SelfSignedConfig.IPAddresses)
	require.Equal(t, 30, certificate.SelfSignedConfig.ValidityDays)
}

func TestServeListLocalNode(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{listResult: nodeapi.ListResult{
		Data:       []nodeapi.Certificate{sampleNodeCertificate(7), sampleNodeCertificate(8)},
		Total:      42,
		Page:       2,
		PageSize:   10,
		TotalPages: 5,
	}}
	dispatcher := localDispatcher(t, client)

	recorder := serveList(t, dispatcher, "?page=2&page_size=10&name=exam&domain=example", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	require.Equal(t, 1, client.listCalls)
	require.Nil(t, client.listNode)
	require.Nil(t, client.listAgent)
	require.Equal(t, nodeapi.Options{Page: 2, PageSize: 10, Name: "exam", Domain: "example"}, client.listOptions)

	payload := decodeCertificateList(t, recorder)
	require.Len(t, payload.Data, 2)
	require.Equal(t, int64(42), payload.Pagination.Total)
	require.Equal(t, 10, payload.Pagination.PerPage)
	require.Equal(t, 2, payload.Pagination.CurrentPage)
	require.Equal(t, int64(5), payload.Pagination.TotalPages)
	requireSampleCertificate(t, payload.Data[0], 7)
	requireSampleCertificate(t, payload.Data[1], 8)
	// The local node runs the shared transformer, so the deployment status is
	// rendered even though the node record carries no file contents.
	require.Equal(t, "not_applicable", payload.Data[0].DeploymentStatus.State)
}

func TestServeGetLocalNode(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{getResult: sampleNodeCertificate(9)}
	dispatcher := localDispatcher(t, client)

	recorder := serveGet(t, dispatcher, "9", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.getCalls)
	require.Nil(t, client.getNode)
	require.Nil(t, client.getAgent)
	require.Equal(t, uint64(9), client.getID)

	payload := decodeCertificate(t, recorder)
	requireSampleCertificate(t, payload, 9)
	require.Equal(t, "not_applicable", payload.DeploymentStatus.State)
}

func TestServeListRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	node := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client := &fakeNodeClient{listResult: nodeapi.ListResult{
		Data:       []nodeapi.Certificate{sampleNodeCertificate(11)},
		Total:      1,
		Page:       1,
		PageSize:   20,
		TotalPages: 1,
	}}
	dispatcher := runtimeDispatcher(t, client, node)

	recorder := serveList(t, dispatcher, "", node)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.listCalls)
	require.Same(t, node, client.listNode)
	require.Same(t, testAgentClient, client.listAgent)

	payload := decodeCertificateList(t, recorder)
	require.Len(t, payload.Data, 1)
	requireSampleCertificate(t, payload.Data[0], 11)
	// A runtime node cannot read the controller filesystem, so the file-backed
	// extras stay absent.
	require.Empty(t, payload.Data[0].SSLCertificate)
	require.Empty(t, payload.Data[0].SSLCertificateKey)
	require.Nil(t, payload.Data[0].CertificateInfo)
	require.Nil(t, payload.Data[0].UsedBy)
	require.NotContains(t, recorder.Body.String(), `"ssl_certificate_key":`)
	require.NotContains(t, recorder.Body.String(), `"certificate_info":`)
	require.NotContains(t, recorder.Body.String(), `"used_by":`)
}

func TestServeGetRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	node := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client := &fakeNodeClient{getResult: sampleNodeCertificate(12)}
	dispatcher := runtimeDispatcher(t, client, node)

	recorder := serveGet(t, dispatcher, "12", node)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.getCalls)
	require.Same(t, node, client.getNode)
	require.Same(t, testAgentClient, client.getAgent)
	require.Equal(t, uint64(12), client.getID)

	payload := decodeCertificate(t, recorder)
	requireSampleCertificate(t, payload, 12)
	require.Empty(t, payload.SSLCertificate)
	require.Empty(t, payload.SSLCertificateKey)
	require.Nil(t, payload.CertificateInfo)
	require.Nil(t, payload.UsedBy)
}

func TestServeModuleUnavailableAnswers409(t *testing.T) {
	testNginxConfig(t)
	unavailable := errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)

	t.Run("list", func(t *testing.T) {
		client := &fakeNodeClient{listErr: unavailable}
		recorder := serveList(t, localDispatcher(t, client), "", nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})

	t.Run("get", func(t *testing.T) {
		client := &fakeNodeClient{getErr: unavailable}
		recorder := serveGet(t, localDispatcher(t, client), "3", nil)
		require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
	})
}

func TestServeGetNotFoundAnswers404(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{getErr: fmt.Errorf("%w: legacy id 5 on node 0", nodeapi.ErrNotFound)}
	recorder := serveGet(t, localDispatcher(t, client), "5", nil)
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "certificate not found")
}

func TestServeGetInvalidIDAnswers400(t *testing.T) {
	testNginxConfig(t)
	for _, id := range []string{"0", "not-a-number"} {
		t.Run(id, func(t *testing.T) {
			client := &fakeNodeClient{}
			recorder := serveGet(t, localDispatcher(t, client), id, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Equal(t, 0, client.getCalls)
		})
	}
}

func TestServeGetDecodeFailureAnswers500(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{getErr: errors.New("decode certificate 5 of node 0: unexpected end of JSON input")}
	recorder := serveGet(t, localDispatcher(t, client), "5", nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
}

func TestServeListDecodeFailureAnswers500(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{listErr: errors.New("decode certificate list of node 0: unexpected end of JSON input")}
	recorder := serveList(t, localDispatcher(t, client), "", nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
}

func TestServeListPaginationDefaultsAndClamp(t *testing.T) {
	testNginxConfig(t)
	originalPageSize := cosySettings.AppSettings.PageSize
	cosySettings.AppSettings.PageSize = 25
	t.Cleanup(func() {
		cosySettings.AppSettings.PageSize = originalPageSize
	})

	tests := []struct {
		name         string
		query        string
		wantPage     int
		wantPageSize int
	}{
		{name: "defaults", query: "", wantPage: 1, wantPageSize: 25},
		{name: "invalid page falls back to one", query: "?page=-3&page_size=10", wantPage: 1, wantPageSize: 10},
		{name: "page size clamp", query: "?page=4&page_size=100000", wantPage: 4, wantPageSize: nodeapi.MaxPageSize},
		{name: "non-positive page size falls back", query: "?page_size=-1", wantPage: 1, wantPageSize: 25},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeNodeClient{listResult: nodeapi.ListResult{Page: test.wantPage, PageSize: test.wantPageSize}}
			recorder := serveList(t, localDispatcher(t, client), test.query, nil)
			require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
			require.Equal(t, test.wantPage, client.listOptions.Page)
			require.Equal(t, test.wantPageSize, client.listOptions.PageSize)
		})
	}
}

func TestServeGetUsesContextIDFallback(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{getResult: sampleNodeCertificate(15)}
	dispatcher := localDispatcher(t, client)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/certs/not-a-number", nil)
	context.Params = gin.Params{{Key: "id", Value: "not-a-number"}}
	context.Set("id", uint64(15))
	dispatcher.ServeGet(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, uint64(15), client.getID)
}

func TestPackageHandlersUseTheDefaultDispatcher(t *testing.T) {
	testNginxConfig(t)
	original := defaultDispatcher
	t.Cleanup(func() {
		defaultDispatcher = original
	})
	client := &fakeNodeClient{listResult: nodeapi.ListResult{Page: 1, PageSize: 20}}
	defaultDispatcher = localDispatcher(t, client)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/certs", nil)
	ServeList(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.listCalls)
}

func TestServeListPaginationFallsBackToRequestedPage(t *testing.T) {
	testNginxConfig(t)
	client := &fakeNodeClient{listResult: nodeapi.ListResult{
		Data:  []nodeapi.Certificate{sampleNodeCertificate(1)},
		Total: 12,
	}}
	recorder := serveList(t, localDispatcher(t, client), "?page=3&page_size=5", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	payload := decodeCertificateList(t, recorder)
	require.Equal(t, int64(12), payload.Pagination.Total)
	require.Equal(t, 5, payload.Pagination.PerPage)
	require.Equal(t, 3, payload.Pagination.CurrentPage)
	require.Equal(t, int64(3), payload.Pagination.TotalPages)
}

// TestServeDeleteLocalNode pins the local delete path: the handler passes the
// controller nginx configuration root and its ssl directory as allowed roots
// and answers the current remove handler shape.
func TestServeDeleteLocalNode(t *testing.T) {
	testNginxConfig(t)
	confDir := filepath.Clean(nginx.GetConfPath())
	sslDir := filepath.Clean(nginx.GetConfPath("ssl"))
	client := &fakeNodeClient{deleteResult: nodeapi.DeleteResult{
		UID:          "uid-9",
		DeletedFiles: []string{"/etc/nginx/ssl/example.pem"},
	}}
	recorder := serveDelete(t, localDispatcher(t, client), "9", nil)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.JSONEq(t, `{"ok":true}`, recorder.Body.String())
	require.Equal(t, 1, client.deleteCalls)
	require.Nil(t, client.deleteNode)
	require.Nil(t, client.deleteAgent)
	require.Equal(t, uint64(9), client.deleteID)
	require.Equal(t, []string{confDir, sslDir}, client.deleteRoots)
}

// TestServeDeleteRuntimeNode keeps the node selection of the delete path
// identical to the read path.
func TestServeDeleteRuntimeNode(t *testing.T) {
	testNginxConfig(t)
	node := &model.Node{Model: model.Model{ID: 42}, Kind: model.NodeKindRuntime, Enabled: true}
	client := &fakeNodeClient{deleteResult: nodeapi.DeleteResult{UID: "uid-11"}}
	recorder := serveDelete(t, runtimeDispatcher(t, client, node), "11", node)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.deleteCalls)
	require.Same(t, node, client.deleteNode)
	require.Same(t, testAgentClient, client.deleteAgent)
	require.Equal(t, uint64(11), client.deleteID)
	require.NotEmpty(t, client.deleteRoots)
}

func TestServeDeleteInvalidIDAnswers400(t *testing.T) {
	for _, id := range []string{"0", "not-a-number"} {
		t.Run(id, func(t *testing.T) {
			client := &fakeNodeClient{}
			recorder := serveDelete(t, localDispatcher(t, client), id, nil)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Equal(t, 0, client.deleteCalls)
		})
	}
}

func TestServeDeleteNotFoundAnswers404(t *testing.T) {
	client := &fakeNodeClient{deleteErr: fmt.Errorf("%w: legacy id 5 on node 0", nodeapi.ErrNotFound)}
	recorder := serveDelete(t, localDispatcher(t, client), "5", nil)
	require.Equal(t, http.StatusNotFound, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "certificate not found")
}

func TestServeDeleteModuleUnavailableAnswers409(t *testing.T) {
	client := &fakeNodeClient{deleteErr: errors.New(`activate cert-store-node module: module "cert-store-node" is not enabled`)}
	recorder := serveDelete(t, localDispatcher(t, client), "5", nil)
	require.Equal(t, http.StatusConflict, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), nodeapi.ModuleName)
}

func TestServeDeleteDecodeFailureAnswers500(t *testing.T) {
	client := &fakeNodeClient{deleteErr: errors.New("decode certificate deletion 5 of node 0: unexpected end of JSON input")}
	recorder := serveDelete(t, localDispatcher(t, client), "5", nil)
	require.Equal(t, http.StatusInternalServerError, recorder.Code, recorder.Body.String())
}

func TestServeDeleteUsesContextIDFallback(t *testing.T) {
	client := &fakeNodeClient{deleteResult: nodeapi.DeleteResult{UID: "uid-15"}}
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodDelete, "/api/certs/not-a-number", nil)
	context.Params = gin.Params{{Key: "id", Value: "not-a-number"}}
	context.Set("id", uint64(15))
	localDispatcher(t, client).ServeDelete(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, uint64(15), client.deleteID)
}

func TestPackageServeDeleteUsesTheDefaultDispatcher(t *testing.T) {
	testNginxConfig(t)
	original := defaultDispatcher
	t.Cleanup(func() {
		defaultDispatcher = original
	})
	client := &fakeNodeClient{deleteResult: nodeapi.DeleteResult{UID: "uid-3"}}
	defaultDispatcher = localDispatcher(t, client)

	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodDelete, "/api/certs/3", nil)
	context.Params = gin.Params{{Key: "id", Value: "3"}}
	ServeDelete(context)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, 1, client.deleteCalls)
}
