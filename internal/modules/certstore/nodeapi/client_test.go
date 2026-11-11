package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newControllerDB opens a throwaway controller database and registers it as the
// process-wide model database. The tests in this package do not run in
// parallel because model.Use is process-wide.
func newControllerDB(t *testing.T) *gorm.DB {
	t.Helper()
	originalSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "cert-nodeapi-test-secret"
	t.Cleanup(func() { settings.CryptoSettings.Secret = originalSecret })

	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "controller.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Cert{}))
	model.Use(db)
	t.Cleanup(func() { model.Use(nil) })
	return db
}

// runtimeNode returns a runtime node with the given id.
func runtimeNode(id uint64) *model.Node {
	return &model.Node{
		Model:   model.Model{ID: id},
		Name:    "node",
		Kind:    model.NodeKindRuntime,
		Enabled: true,
	}
}

// fakeRunner answers certificate node module actions and records every call.
type fakeRunner struct {
	// statusCount is the certificate count certs.status reports. Zero makes
	// the seeder run a seed; a positive value skips it.
	statusCount int64
	// listResponses are returned by certs.list in order; the last one repeats.
	listResponses [][]byte
	listIndex     int
	// getResponse is returned by certs.get. Empty means record not found.
	getResponse []byte
	// getByPathResponse is returned by certs.get_by_path. Empty means record
	// not found with the stable certificate_not_found code.
	getByPathResponse []byte
	// exportResponse is returned by certs.export. Empty means record not found.
	exportResponse []byte
	// deleteResponse is returned by certs.delete. Empty means record not found.
	deleteResponse []byte
	// createResponse is returned by certs.create. Empty reports a failure.
	createResponse []byte
	// updateResponse is returned by certs.update. Empty means record not found.
	updateResponse []byte
	// runErr fails every action when set.
	runErr error

	actions []string
	names   []string
	params  []map[string]any
	nodes   []*model.Node
	clients []*agentclient.Client
}

// Run implements nodeseed.Runner.
func (f *fakeRunner) Run(_ context.Context, node *model.Node, client *agentclient.Client, name, action string, params map[string]any) ([]byte, error) {
	f.actions = append(f.actions, action)
	f.names = append(f.names, name)
	f.params = append(f.params, params)
	f.nodes = append(f.nodes, node)
	f.clients = append(f.clients, client)
	if f.runErr != nil {
		return nil, f.runErr
	}
	switch action {
	case nodeseed.ActionStatus:
		return []byte(fmt.Sprintf(`{"ok":true,"counts":{"certificates":%d}}`, f.statusCount)), nil
	case nodeseed.ActionSeed:
		return []byte(`{"ok":true,"created":0,"updated":0,"skipped":0}`), nil
	case ActionList:
		if len(f.listResponses) == 0 {
			return []byte(`{"ok":true,"certificates":[]}`), nil
		}
		index := f.listIndex
		if index >= len(f.listResponses) {
			index = len(f.listResponses) - 1
		}
		f.listIndex++
		return f.listResponses[index], nil
	case nodeseed.ActionGet:
		if f.getResponse == nil {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found"}`), nil
		}
		return f.getResponse, nil
	case ActionGetByPath:
		if f.getByPathResponse == nil {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found: ssl_certificate_path","code":"certificate_not_found"}`), nil
		}
		return f.getByPathResponse, nil
	case ActionExport:
		if f.exportResponse == nil {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found"}`), nil
		}
		return f.exportResponse, nil
	case ActionDelete:
		if f.deleteResponse == nil {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found: 11111111-1111-4111-8111-111111111111","code":"certificate_not_found"}`), nil
		}
		return f.deleteResponse, nil
	case ActionCreate:
		if f.createResponse == nil {
			return []byte(`{"ok":false,"error":"certs.create failed"}`), nil
		}
		return f.createResponse, nil
	case ActionUpdate:
		if f.updateResponse == nil {
			return []byte(`{"ok":false,"error":"certshard: certificate record not found","code":"certificate_not_found"}`), nil
		}
		return f.updateResponse, nil
	default:
		return nil, fmt.Errorf("unexpected action %s", action)
	}
}

// newTestClient returns a client over the fake runner with a no-op module
// activation.
func newTestClient(runner *fakeRunner) *Client {
	return New(Dependencies{
		Runner: runner,
		EnsureModule: func(context.Context, *model.Node, *agentclient.Client, string) error {
			return nil
		},
	})
}

// listPayload is a certs.list result with a fully backed record, a record whose
// legacy id only exists in the payload, and a node-native record without a
// legacy id. The payload also carries a private key to prove that the adapter
// never forwards a material field.
const listPayload = `{
  "ok": true,
  "certificates": [
    {
      "uid": "uid-controller",
      "name": "example",
      "filename": "example.conf",
      "ssl_certificate_path": "/etc/nginx/ssl/example/fullchain.cer",
      "ssl_certificate_key_path": "/etc/nginx/ssl/example/private.key",
      "fingerprint": "AA:BB:CC",
      "domains": ["example.com", "www.example.com"],
      "auto_cert": 1,
      "challenge_method": "dns01",
      "profile": "shortlived",
      "key_type": "EC256",
      "issue_node_id": 7,
      "sync_node_ids": [7, 8],
      "status": "success",
      "last_error": "",
      "last_attempt_at": "2026-03-04T05:06:07Z",
      "created_at": "2026-01-02T03:04:05Z",
      "updated_at": "2026-02-03T04:05:06Z",
      "legacy_id": 41,
      "payload": {
        "legacy_id": 41,
        "must_staple": true,
        "lego_disable_cname_support": true,
        "disable_authoritative_ns_propagation": true,
        "enable_common_name": true,
        "revoke_old": true,
        "log": "issuance log",
        "self_signed_config": {"ip_addresses": ["127.0.0.1"], "validity_days": 30},
        "dns_credential_id": 3,
        "acme_user_id": 4,
        "private_key": "-----BEGIN PRIVATE KEY-----"
      },
      "files": [{"kind": "certificate", "path": "/etc/nginx/ssl/example/fullchain.cer"}]
    },
    {"uid": "uid-payload", "name": "payload-only", "payload": {"legacy_id": 42}},
    {"uid": "uid-native", "name": "native", "domains": [], "payload": {}}
  ]
}`

func TestListMapsNodeRecordToControllerShape(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, listResponses: [][]byte{[]byte(listPayload)}}
	client := newTestClient(runner)

	result, err := client.List(context.Background(), nil, nil, Options{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionList}, runner.actions)
	require.Equal(t, ModuleName, runner.names[1])
	require.Nil(t, runner.nodes[1], "the local full core dispatches without a node row")

	listParams := runner.params[1]
	require.Equal(t, nodeseed.LocalNodeKey, listParams["node_key"])
	require.Equal(t, 10, listParams["limit"])
	require.Equal(t, 0, listParams["offset"])
	require.NotContains(t, listParams, "name_like")

	require.Equal(t, 1, result.Page)
	require.Equal(t, 10, result.PageSize)
	require.EqualValues(t, 3, result.Total)
	require.EqualValues(t, 1, result.TotalPages)
	require.Len(t, result.Data, 3)

	first := result.Data[0]
	require.EqualValues(t, 41, first.ID)
	require.EqualValues(t, 41, first.LegacyID)
	require.Equal(t, "uid-controller", first.UID)
	require.Equal(t, nodeseed.LocalNodeKey, first.NodeKey)
	require.Equal(t, "example", first.Name)
	require.Equal(t, []string{"example.com", "www.example.com"}, first.Domains)
	require.Equal(t, "example.conf", first.Filename)
	require.Equal(t, "/etc/nginx/ssl/example/fullchain.cer", first.SSLCertificatePath)
	require.Equal(t, "/etc/nginx/ssl/example/private.key", first.SSLCertificateKeyPath)
	require.Equal(t, "AA:BB:CC", first.Fingerprint)
	require.Equal(t, 1, first.AutoCert)
	require.Equal(t, "dns01", first.ChallengeMethod)
	require.Equal(t, "shortlived", first.Profile)
	require.Equal(t, "EC256", first.KeyType)
	require.EqualValues(t, 7, first.IssueNodeID)
	require.Equal(t, []uint64{7, 8}, first.SyncNodeIDs)
	require.Equal(t, "success", first.Status)
	require.Empty(t, first.LastError)
	require.NotNil(t, first.LastAttemptAt)
	require.Equal(t, time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC), *first.LastAttemptAt)
	require.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), first.CreatedAt)
	require.True(t, first.MustStaple)
	require.True(t, first.LegoDisableCNAMESupport)
	require.True(t, first.DisableAuthoritativeNSPropagation)
	require.True(t, first.EnableCommonName)
	require.True(t, first.RevokeOld)
	require.NotNil(t, first.SelfSignedConfig)
	require.Equal(t, []string{"127.0.0.1"}, first.SelfSignedConfig.IPAddresses)
	require.Equal(t, 30, first.SelfSignedConfig.ValidityDays)
	require.EqualValues(t, 3, first.DNSCredentialID)
	require.EqualValues(t, 4, first.ACMEUserID)

	// The legacy id is decoded from the payload when the module does not render
	// the top-level field.
	second := result.Data[1]
	require.EqualValues(t, 42, second.ID)
	require.EqualValues(t, 42, second.LegacyID)
	require.Equal(t, "uid-payload", second.UID)
	require.NotNil(t, second.Domains)
	require.Empty(t, second.Domains)

	// A record created on the node has no transitional id; it stays addressable
	// by uid only.
	native := result.Data[2]
	require.Zero(t, native.ID)
	require.Zero(t, native.LegacyID)
	require.Equal(t, "uid-native", native.UID)
	require.NotNil(t, native.Domains)
	require.NotNil(t, native.SyncNodeIDs)

	// No material or opaque payload field is ever forwarded.
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	var decoded struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	for _, key := range []string{
		"private_key", "certificate", "issuer_certificate", "issuerCertificate",
		"csr", "material", "payload", "files", "log",
	} {
		require.NotContains(t, decoded.Data[0], key)
	}
}

func TestListUsesModuleTotalWhenReported(t *testing.T) {
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{[]byte(`{"ok":true,"total":12,"count":5,"certificates":[{"uid":"uid-1","legacy_id":1}]}`)},
	}
	client := newTestClient(runner)
	node := runtimeNode(7)

	result, err := client.List(context.Background(), node, nil, Options{Page: 1, PageSize: 5})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionList}, runner.actions)
	require.Same(t, node, runner.nodes[1])

	listParams := runner.params[1]
	require.Equal(t, "7", listParams["node_key"])
	require.Equal(t, 5, listParams["limit"])
	require.Equal(t, 0, listParams["offset"])
	require.EqualValues(t, 12, result.Total)
	require.EqualValues(t, 3, result.TotalPages)
	require.Len(t, result.Data, 1)
	require.Equal(t, "7", result.Data[0].NodeKey)
}

func TestListNormalizesPagination(t *testing.T) {
	cases := []struct {
		name           string
		options        Options
		wantLimit      int
		wantOffset     int
		wantPage       int
		wantPageSize   int
		wantTotalPages int64
	}{
		{name: "defaults", options: Options{}, wantLimit: DefaultPageSize, wantOffset: 0, wantPage: 1, wantPageSize: DefaultPageSize, wantTotalPages: 0},
		{name: "later page", options: Options{Page: 3, PageSize: 25}, wantLimit: 25, wantOffset: 50, wantPage: 3, wantPageSize: 25, wantTotalPages: 2},
		{name: "clamps page size", options: Options{Page: 1, PageSize: 1000}, wantLimit: MaxPageSize, wantOffset: 0, wantPage: 1, wantPageSize: MaxPageSize, wantTotalPages: 0},
		{name: "clamps page", options: Options{Page: -2, PageSize: 10}, wantLimit: 10, wantOffset: 0, wantPage: 1, wantPageSize: 10, wantTotalPages: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{statusCount: 1, listResponses: [][]byte{[]byte(`{"ok":true,"certificates":[]}`)}}
			client := newTestClient(runner)
			result, err := client.List(context.Background(), nil, nil, tc.options)
			require.NoError(t, err)
			require.Equal(t, tc.wantLimit, runner.params[1]["limit"])
			require.Equal(t, tc.wantOffset, runner.params[1]["offset"])
			require.Equal(t, tc.wantPage, result.Page)
			require.Equal(t, tc.wantPageSize, result.PageSize)
			require.NotNil(t, result.Data)
			require.Empty(t, result.Data)
			require.EqualValues(t, tc.wantOffset, result.Total)
			require.EqualValues(t, tc.wantTotalPages, result.TotalPages)
		})
	}
}

func TestListSeedsLocalNodeBeforeReading(t *testing.T) {
	newControllerDB(t)
	runner := &fakeRunner{statusCount: 0, listResponses: [][]byte{[]byte(`{"ok":true,"certificates":[]}`)}}
	client := newTestClient(runner)

	result, err := client.List(context.Background(), nil, nil, Options{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, nodeseed.ActionSeed, ActionList}, runner.actions)

	seedParams := runner.params[1]
	require.Equal(t, nodeseed.LocalNodeKey, seedParams["node_key"])
	certificates, ok := seedParams["certificates"].([]certnode.SeedCertificate)
	require.True(t, ok, "the seed payload carries a typed certificate slice")
	require.Empty(t, certificates)
	require.Empty(t, result.Data)
	require.NotNil(t, result.Data)

	// The seeder remembers the local node, so a second read does not ask for
	// the status again.
	runner.actions = nil
	_, err = client.List(context.Background(), nil, nil, Options{})
	require.NoError(t, err)
	require.Equal(t, []string{ActionList}, runner.actions)
}

func TestListSeedsRuntimeNodeMetadataOnly(t *testing.T) {
	db := newControllerDB(t)
	cert := &model.Cert{Name: "remote", Filename: "remote.conf", IssueNodeID: 7}
	require.NoError(t, db.Create(cert).Error)
	node := runtimeNode(7)
	runner := &fakeRunner{statusCount: 0, listResponses: [][]byte{[]byte(`{"ok":true,"certificates":[]}`)}}
	client := newTestClient(runner)

	_, err := client.List(context.Background(), node, nil, Options{})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, nodeseed.ActionSeed, ActionList}, runner.actions)
	for _, dispatched := range runner.nodes {
		require.Same(t, node, dispatched)
	}

	seedParams := runner.params[1]
	require.Equal(t, "7", seedParams["node_key"])
	certificates := seedParams["certificates"].([]certnode.SeedCertificate)
	require.Len(t, certificates, 1)
	require.Equal(t, nodeseed.CertificateUID(cert.ID), certificates[0].UID)
	require.Nil(t, certificates[0].Material, "a runtime node receives metadata only")
}

func TestListFiltersByDomainAcrossNodePages(t *testing.T) {
	firstPage := make([]map[string]any, 0, scanPageSize)
	for index := 0; index < scanPageSize; index++ {
		domain := "other.test"
		if index < 3 {
			domain = "example.com"
		}
		firstPage = append(firstPage, map[string]any{
			"uid":       fmt.Sprintf("uid-%03d", index),
			"domains":   []string{domain},
			"legacy_id": index + 1,
		})
	}
	secondPage := []map[string]any{
		{"uid": "uid-tail-1", "domains": []string{"api.example.com"}, "legacy_id": 900},
		{"uid": "uid-tail-2", "domains": []string{"other.test"}, "legacy_id": 901},
	}
	encode := func(records []map[string]any) []byte {
		raw, err := json.Marshal(map[string]any{"ok": true, "certificates": records})
		require.NoError(t, err)
		return raw
	}
	runner := &fakeRunner{statusCount: 1, listResponses: [][]byte{encode(firstPage), encode(secondPage)}}
	client := newTestClient(runner)

	result, err := client.List(context.Background(), nil, nil, Options{Page: 2, PageSize: 2, Domain: "EXAMPLE.COM"})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionList, ActionList}, runner.actions)
	require.Equal(t, 0, runner.params[1]["offset"])
	require.Equal(t, scanPageSize, runner.params[1]["limit"])
	require.Equal(t, scanPageSize, runner.params[2]["offset"])

	require.EqualValues(t, 4, result.Total)
	require.EqualValues(t, 2, result.TotalPages)
	require.Len(t, result.Data, 2)
	require.Equal(t, "uid-002", result.Data[0].UID)
	require.Equal(t, "uid-tail-1", result.Data[1].UID)
}

func TestListActivatesCertificateModule(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, listResponses: [][]byte{[]byte(`{"ok":true,"certificates":[]}`)}}
	var ensured []string
	client := New(Dependencies{
		Runner: runner,
		EnsureModule: func(_ context.Context, node *model.Node, client *agentclient.Client, name string) error {
			require.Nil(t, node)
			require.Nil(t, client)
			ensured = append(ensured, name)
			return nil
		},
	})
	_, err := client.List(context.Background(), nil, nil, Options{})
	require.NoError(t, err)
	require.Equal(t, []string{ModuleName}, ensured)
}

func TestListFailsWhenModuleIsUnavailable(t *testing.T) {
	runner := &fakeRunner{}
	client := New(Dependencies{
		Runner: runner,
		EnsureModule: func(context.Context, *model.Node, *agentclient.Client, string) error {
			return errors.New(`module "cert-store-node" is not enabled`)
		},
	})
	_, err := client.List(context.Background(), nil, nil, Options{})
	require.ErrorContains(t, err, ModuleName)
	require.ErrorContains(t, err, "not enabled")
	require.Empty(t, runner.actions, "no module action may run and there is no controller fallback")
}

func TestListRejectsRuntimeNodeWithoutID(t *testing.T) {
	runner := &fakeRunner{}
	client := newTestClient(runner)
	_, err := client.List(context.Background(), &model.Node{Kind: model.NodeKindRuntime}, nil, Options{})
	require.ErrorContains(t, err, "runtime node id is required")
	require.Empty(t, runner.actions)
}

func TestListPropagatesModuleActionFailure(t *testing.T) {
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{[]byte(`{"ok":false,"error":"certificate node database is locked"}`)},
	}
	client := newTestClient(runner)
	_, err := client.List(context.Background(), nil, nil, Options{})
	require.ErrorContains(t, err, "certificate node database is locked")
}

func TestListPropagatesRunnerError(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, runErr: errors.New("agent is offline")}
	client := newTestClient(runner)
	_, err := client.List(context.Background(), nil, nil, Options{})
	require.ErrorContains(t, err, "agent is offline")
}

func TestListDoesNotFallBackToControllerDatabase(t *testing.T) {
	model.Use(nil)
	t.Cleanup(func() { model.Use(nil) })
	runner := &fakeRunner{statusCount: 0}
	client := newTestClient(runner)

	_, err := client.List(context.Background(), nil, nil, Options{})
	require.ErrorContains(t, err, "controller database is unavailable")
	require.Equal(t, []string{nodeseed.ActionStatus}, runner.actions, "no list action may run without a controller seed source")
}

func TestListRejectsMalformedPayload(t *testing.T) {
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{[]byte(`{"ok":true,"certificates":[{"uid":"uid-1","legacy_id":1,"payload":{"must_staple":"yes"}}]}`)},
	}
	client := newTestClient(runner)
	_, err := client.List(context.Background(), nil, nil, Options{})
	require.ErrorContains(t, err, "must_staple")
}

func TestGetByLegacyID(t *testing.T) {
	runner := &fakeRunner{
		statusCount: 1,
		getResponse: []byte(`{"ok":true,"certificate":{"uid":"uid-55","legacy_id":55,"name":"example","domains":["example.com"],"payload":{"must_staple":true}}}`),
	}
	client := newTestClient(runner)

	certificate, err := client.Get(context.Background(), nil, nil, 55)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, nodeseed.ActionGet}, runner.actions)
	require.Equal(t, nodeseed.LocalNodeKey, runner.params[1]["node_key"])
	require.Equal(t, int64(55), runner.params[1]["legacy_id"])
	require.EqualValues(t, 55, certificate.ID)
	require.EqualValues(t, 55, certificate.LegacyID)
	require.Equal(t, "uid-55", certificate.UID)
	require.Equal(t, nodeseed.LocalNodeKey, certificate.NodeKey)
	require.True(t, certificate.MustStaple)
}

func TestGetRejectsInvalidLegacyID(t *testing.T) {
	runner := &fakeRunner{statusCount: 1}
	client := newTestClient(runner)

	_, err := client.Get(context.Background(), nil, nil, 0)
	require.ErrorIs(t, err, ErrInvalidLegacyID)
	_, err = client.Get(context.Background(), nil, nil, math.MaxUint64)
	require.ErrorIs(t, err, ErrInvalidLegacyID)
	require.Empty(t, runner.actions)
}

func TestGetReportsMissingRecord(t *testing.T) {
	t.Run("module reports not found", func(t *testing.T) {
		runner := &fakeRunner{
			statusCount: 1,
			getResponse: []byte(`{"ok":false,"error":"certshard: certificate record not found"}`),
		}
		client := newTestClient(runner)
		_, err := client.Get(context.Background(), nil, nil, 55)
		require.ErrorIs(t, err, ErrNotFound)
		require.ErrorContains(t, err, "legacy id 55")
	})
	t.Run("module returns no certificate", func(t *testing.T) {
		runner := &fakeRunner{statusCount: 1, getResponse: []byte(`{"ok":true}`)}
		client := newTestClient(runner)
		_, err := client.Get(context.Background(), nil, nil, 55)
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestGetRejectsMismatchedLegacyID(t *testing.T) {
	runner := &fakeRunner{
		statusCount: 1,
		getResponse: []byte(`{"ok":true,"certificate":{"uid":"uid-56","legacy_id":56}}`),
	}
	client := newTestClient(runner)
	_, err := client.Get(context.Background(), nil, nil, 55)
	require.ErrorContains(t, err, "returned certificate 56")
}

func TestGetByPath(t *testing.T) {
	runner := &fakeRunner{
		statusCount: 1,
		getByPathResponse: []byte(`{"ok":true,"certificate":{
			"uid":"uid-77","legacy_id":77,"name":"example",
			"filename":"example.conf",
			"ssl_certificate_path":"/etc/nginx/ssl/example/fullchain.cer",
			"ssl_certificate_key_path":"/etc/nginx/ssl/example/private.key",
			"key_type":"EC256","payload":{"must_staple":true}
		}}`),
	}
	client := newTestClient(runner)

	certificate, err := client.GetByPath(context.Background(), nil, nil, "/etc/nginx/ssl/example/fullchain.cer")
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionGetByPath}, runner.actions)
	require.Equal(t, nodeseed.LocalNodeKey, runner.params[1]["node_key"])
	require.Equal(t, "/etc/nginx/ssl/example/fullchain.cer", runner.params[1]["path"])
	require.EqualValues(t, 77, certificate.LegacyID)
	require.Equal(t, "uid-77", certificate.UID)
	require.Equal(t, nodeseed.LocalNodeKey, certificate.NodeKey)
	require.Equal(t, "/etc/nginx/ssl/example/fullchain.cer", certificate.SSLCertificatePath)
	require.Equal(t, "/etc/nginx/ssl/example/private.key", certificate.SSLCertificateKeyPath)
	require.Equal(t, "EC256", certificate.KeyType)
	require.True(t, certificate.MustStaple)
}

func TestGetByPathSeedsLocalNodeBeforeReading(t *testing.T) {
	newControllerDB(t)
	runner := &fakeRunner{
		statusCount: 0,
		getByPathResponse: []byte(`{"ok":true,"certificate":{
			"uid":"uid-78","ssl_certificate_path":"/etc/nginx/ssl/example/fullchain.cer"
		}}`),
	}
	client := newTestClient(runner)

	_, err := client.GetByPath(context.Background(), nil, nil, "/etc/nginx/ssl/example/fullchain.cer")
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, nodeseed.ActionSeed, ActionGetByPath}, runner.actions)
	require.Equal(t, nodeseed.LocalNodeKey, runner.params[1]["node_key"])
}

func TestGetByPathReportsMissingRecord(t *testing.T) {
	t.Run("module reports the not-found code", func(t *testing.T) {
		runner := &fakeRunner{statusCount: 1}
		client := newTestClient(runner)
		_, err := client.GetByPath(context.Background(), nil, nil, "/etc/nginx/ssl/missing.pem")
		require.ErrorIs(t, err, ErrNotFound)
		require.ErrorContains(t, err, "ssl_certificate_path")
	})
	t.Run("module returns no certificate", func(t *testing.T) {
		runner := &fakeRunner{statusCount: 1, getByPathResponse: []byte(`{"ok":true}`)}
		client := newTestClient(runner)
		_, err := client.GetByPath(context.Background(), nil, nil, "/etc/nginx/ssl/missing.pem")
		require.ErrorIs(t, err, ErrNotFound)
	})
	t.Run("module only reports a textual not-found error", func(t *testing.T) {
		runner := &fakeRunner{
			statusCount:       1,
			getByPathResponse: []byte(`{"ok":false,"error":"certshard: certificate record not found"}`),
		}
		client := newTestClient(runner)
		_, err := client.GetByPath(context.Background(), nil, nil, "/etc/nginx/ssl/missing.pem")
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestGetByPathRejectsInvalidPath(t *testing.T) {
	runner := &fakeRunner{statusCount: 1}
	client := newTestClient(runner)
	_, err := client.GetByPath(context.Background(), nil, nil, "   ")
	require.ErrorIs(t, err, ErrInvalidPath)
	require.Empty(t, runner.actions)
}

func TestGetByPathRejectsMismatchedPath(t *testing.T) {
	runner := &fakeRunner{
		statusCount: 1,
		getByPathResponse: []byte(`{"ok":true,"certificate":{
			"uid":"uid-79","ssl_certificate_path":"/etc/nginx/ssl/other/fullchain.cer"
		}}`),
	}
	client := newTestClient(runner)
	_, err := client.GetByPath(context.Background(), nil, nil, "/etc/nginx/ssl/example/fullchain.cer")
	require.ErrorContains(t, err, "returned certificate at path")
}

func TestGetByPathPropagatesFailure(t *testing.T) {
	runner := &fakeRunner{
		statusCount:       1,
		getByPathResponse: []byte(`{"ok":false,"error":"certificate node database is locked"}`),
	}
	client := newTestClient(runner)
	_, err := client.GetByPath(context.Background(), nil, nil, "/etc/nginx/ssl/example/fullchain.cer")
	require.ErrorContains(t, err, "certificate node database is locked")
	require.NotErrorIs(t, err, ErrNotFound)
}

func TestGetRejectsMalformedResponse(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, getResponse: []byte(`not-json`)}
	client := newTestClient(runner)
	_, err := client.Get(context.Background(), nil, nil, 55)
	require.ErrorContains(t, err, "decode certificate 55")
}

func TestExportReadsRecordedPEMs(t *testing.T) {
	runner := &fakeRunner{
		statusCount: 1,
		exportResponse: []byte(`{"ok":true,"uid":"uid-55",
			"certificate_pem":"-----BEGIN CERTIFICATE-----\nCERT\n-----END CERTIFICATE-----\n",
			"key_pem":"-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n"}`),
	}
	client := newTestClient(runner)

	certPEM, keyPEM, err := client.Export(context.Background(), nil, nil, 55)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionExport}, runner.actions)
	require.Equal(t, ModuleName, runner.names[1])
	require.Nil(t, runner.nodes[1], "the local full core dispatches without a node row")
	require.Equal(t, nodeseed.LocalNodeKey, runner.params[1]["node_key"])
	require.Equal(t, int64(55), runner.params[1]["legacy_id"])
	require.Equal(t, true, runner.params[1]["include_key"], "the download needs the key for the key, pfx and zip formats")
	require.Contains(t, certPEM, "BEGIN CERTIFICATE")
	require.Contains(t, keyPEM, "BEGIN PRIVATE KEY")
}

func TestExportSeedsLocalNodeBeforeReading(t *testing.T) {
	newControllerDB(t)
	runner := &fakeRunner{
		statusCount:    0,
		exportResponse: []byte(`{"ok":true,"uid":"uid-55","certificate_pem":"CERT","key_pem":"KEY"}`),
	}
	client := newTestClient(runner)

	_, _, err := client.Export(context.Background(), nil, nil, 55)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, nodeseed.ActionSeed, ActionExport}, runner.actions)
	require.Equal(t, nodeseed.LocalNodeKey, runner.params[1]["node_key"])
}

func TestExportOfRuntimeNodeUsesTheNode(t *testing.T) {
	runner := &fakeRunner{
		statusCount:    1,
		exportResponse: []byte(`{"ok":true,"uid":"uid-55","certificate_pem":"CERT","key_pem":"KEY"}`),
	}
	client := newTestClient(runner)
	node := runtimeNode(7)

	_, _, err := client.Export(context.Background(), node, nil, 55)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionExport}, runner.actions)
	require.Same(t, node, runner.nodes[1])
	require.Equal(t, "7", runner.params[1]["node_key"])
}

func TestExportRejectsInvalidLegacyID(t *testing.T) {
	runner := &fakeRunner{statusCount: 1}
	client := newTestClient(runner)

	_, _, err := client.Export(context.Background(), nil, nil, 0)
	require.ErrorIs(t, err, ErrInvalidLegacyID)
	_, _, err = client.Export(context.Background(), nil, nil, math.MaxUint64)
	require.ErrorIs(t, err, ErrInvalidLegacyID)
	require.Empty(t, runner.actions)
}

func TestExportReportsMissingRecord(t *testing.T) {
	t.Run("module reports not found", func(t *testing.T) {
		runner := &fakeRunner{
			statusCount:    1,
			exportResponse: []byte(`{"ok":false,"error":"certshard: certificate record not found"}`),
		}
		client := newTestClient(runner)
		_, _, err := client.Export(context.Background(), nil, nil, 55)
		require.ErrorIs(t, err, ErrNotFound)
		require.ErrorContains(t, err, "legacy id 55")
	})
	t.Run("module returns no certificate PEM", func(t *testing.T) {
		runner := &fakeRunner{statusCount: 1, exportResponse: []byte(`{"ok":true,"uid":"uid-55"}`)}
		client := newTestClient(runner)
		_, _, err := client.Export(context.Background(), nil, nil, 55)
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestExportPropagatesModuleFailure(t *testing.T) {
	runner := &fakeRunner{
		statusCount:    1,
		exportResponse: []byte(`{"ok":false,"error":"read recorded ssl_certificate_path: no such file or directory"}`),
	}
	client := newTestClient(runner)
	_, _, err := client.Export(context.Background(), nil, nil, 55)
	require.ErrorContains(t, err, "ssl_certificate_path")
	require.NotErrorIs(t, err, ErrNotFound)
}

func TestExportRejectsMalformedResponse(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, exportResponse: []byte(`not-json`)}
	client := newTestClient(runner)
	_, _, err := client.Export(context.Background(), nil, nil, 55)
	require.ErrorContains(t, err, "decode certificate export 55")
}

func TestExportPropagatesRunnerError(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, runErr: errors.New("agent is offline")}
	client := newTestClient(runner)
	_, _, err := client.Export(context.Background(), nil, nil, 55)
	require.ErrorContains(t, err, "agent is offline")
}

// TestDeleteRemovesNodeRecordWithBoundedRoots covers the adapter contract:
// legacy_id addressing, module activation and seed, the delete_files marker and
// the root list the node uses to bound the file cleanup.
func TestDeleteRemovesNodeRecordWithBoundedRoots(t *testing.T) {
	runner := &fakeRunner{
		statusCount:    1,
		deleteResponse: []byte(`{"ok":true,"uid":"uid-55","deleted_files":["/etc/nginx/ssl/example.pem","/etc/nginx/ssl/example.key"],"deleted_dir":"/etc/nginx/ssl/example"}`),
	}
	client := newTestClient(runner)

	result, err := client.Delete(context.Background(), nil, nil, 55, []string{"/etc/nginx", "/etc/nginx/ssl", " "})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionDelete}, runner.actions)
	require.Equal(t, ModuleName, runner.names[1])
	require.Nil(t, runner.nodes[1], "the local full core dispatches without a node row")
	require.Equal(t, nodeseed.LocalNodeKey, runner.params[1]["node_key"])
	require.Equal(t, int64(55), runner.params[1]["legacy_id"])
	require.Equal(t, true, runner.params[1]["delete_files"])
	require.Equal(t, []string{"/etc/nginx", "/etc/nginx/ssl"}, runner.params[1]["allowed_roots"])
	require.Equal(t, "uid-55", result.UID)
	require.Equal(t, []string{"/etc/nginx/ssl/example.pem", "/etc/nginx/ssl/example.key"}, result.DeletedFiles)
	require.Equal(t, "/etc/nginx/ssl/example", result.DeletedDir)
}

// TestDeleteWithoutRootsKeepsFiles proves an empty root list never asks the
// node to remove a file.
func TestDeleteWithoutRootsKeepsFiles(t *testing.T) {
	runner := &fakeRunner{
		statusCount:    1,
		deleteResponse: []byte(`{"ok":true,"uid":"uid-56","deleted_files":[]}`),
	}
	client := newTestClient(runner)

	result, err := client.Delete(context.Background(), nil, nil, 56, []string{"  "})
	require.NoError(t, err)
	require.NotContains(t, runner.params[1], "delete_files")
	require.NotContains(t, runner.params[1], "allowed_roots")
	require.Empty(t, result.DeletedFiles)
	require.NotNil(t, result.DeletedFiles)
}

// TestDeleteOfRuntimeNodeUsesTheNode keeps the node selection of the delete
// path identical to the read path.
func TestDeleteOfRuntimeNodeUsesTheNode(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, deleteResponse: []byte(`{"ok":true,"uid":"uid-57"}`)}
	client := newTestClient(runner)
	node := runtimeNode(7)

	result, err := client.Delete(context.Background(), node, nil, 57, []string{"/etc/nginx"})
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionDelete}, runner.actions)
	require.Same(t, node, runner.nodes[1])
	require.Equal(t, "7", runner.params[1]["node_key"])
	require.Equal(t, "uid-57", result.UID)
}

func TestDeleteRejectsInvalidLegacyID(t *testing.T) {
	runner := &fakeRunner{statusCount: 1}
	client := newTestClient(runner)

	_, err := client.Delete(context.Background(), nil, nil, 0, []string{"/etc/nginx"})
	require.ErrorIs(t, err, ErrInvalidLegacyID)
	_, err = client.Delete(context.Background(), nil, nil, math.MaxUint64, []string{"/etc/nginx"})
	require.ErrorIs(t, err, ErrInvalidLegacyID)
	require.Empty(t, runner.actions)
}

func TestDeleteReportsMissingRecord(t *testing.T) {
	t.Run("module reports the not-found code", func(t *testing.T) {
		runner := &fakeRunner{statusCount: 1}
		client := newTestClient(runner)
		_, err := client.Delete(context.Background(), nil, nil, 55, []string{"/etc/nginx"})
		require.ErrorIs(t, err, ErrNotFound)
		require.ErrorContains(t, err, "legacy id 55")
	})
	t.Run("module only reports a textual not-found error", func(t *testing.T) {
		runner := &fakeRunner{
			statusCount:    1,
			deleteResponse: []byte(`{"ok":false,"error":"certshard: certificate record not found"}`),
		}
		client := newTestClient(runner)
		_, err := client.Delete(context.Background(), nil, nil, 55, []string{"/etc/nginx"})
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestDeletePropagatesModuleFailure(t *testing.T) {
	runner := &fakeRunner{
		statusCount:    1,
		deleteResponse: []byte(`{"ok":false,"error":"remove the self-signed certificate directory: permission denied"}`),
	}
	client := newTestClient(runner)
	_, err := client.Delete(context.Background(), nil, nil, 55, []string{"/etc/nginx"})
	require.ErrorContains(t, err, "permission denied")
	require.NotErrorIs(t, err, ErrNotFound)
}

func TestDeleteRejectsMalformedResponse(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, deleteResponse: []byte(`not-json`)}
	client := newTestClient(runner)
	_, err := client.Delete(context.Background(), nil, nil, 55, []string{"/etc/nginx"})
	require.ErrorContains(t, err, "decode certificate deletion 55")
}

func TestDeleteRejectsResponseWithoutUID(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, deleteResponse: []byte(`{"ok":true,"deleted_files":[]}`)}
	client := newTestClient(runner)
	_, err := client.Delete(context.Background(), nil, nil, 55, []string{"/etc/nginx"})
	require.ErrorContains(t, err, "without a uid")
}

func TestDeletePropagatesRunnerError(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, runErr: errors.New("agent is offline")}
	client := newTestClient(runner)
	_, err := client.Delete(context.Background(), nil, nil, 55, []string{"/etc/nginx"})
	require.ErrorContains(t, err, "agent is offline")
}
