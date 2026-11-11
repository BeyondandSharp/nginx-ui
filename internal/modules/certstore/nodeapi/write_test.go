package nodeapi

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/agentclient"
	"github.com/0xJacky/Nginx-UI/internal/modules/certnode"
	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/stretchr/testify/require"
)

// certificateWriteEnvelope builds one certs.create or certs.update result with
// a fully populated node record.
func certificateWriteEnvelope(t *testing.T, legacyID int64, name string) []byte {
	t.Helper()
	record := map[string]any{
		"uid":                      "uid-written",
		"name":                     name,
		"filename":                 "written.conf",
		"ssl_certificate_path":     "/etc/nginx/ssl/written.pem",
		"ssl_certificate_key_path": "/etc/nginx/ssl/written.key",
		"domains":                  []string{"written.example.com"},
		"auto_cert":                1,
		"challenge_method":         "dns01",
		"profile":                  "shortlived",
		"key_type":                 "EC256",
		"issue_node_id":            7,
		"sync_node_ids":            []uint64{7, 8},
		"status":                   "pending",
		"legacy_id":                legacyID,
		"payload": map[string]any{
			"legacy_id":         legacyID,
			"must_staple":       true,
			"dns_credential_id": 3,
			"acme_user_id":      4,
			"self_signed_config": map[string]any{
				"ip_addresses":  []string{"127.0.0.1"},
				"validity_days": 30,
			},
		},
	}
	raw, err := json.Marshal(map[string]any{"ok": true, "certificate": record})
	require.NoError(t, err)
	return raw
}

// sampleWriteRequest builds one controller write payload.
func sampleWriteRequest() CertificateWrite {
	return CertificateWrite{
		Name:                              "written.example.com",
		Domains:                           []string{"written.example.com", "www.written.example.com"},
		Filename:                          "written.conf",
		SSLCertificatePath:                "/etc/nginx/ssl/written.pem",
		SSLCertificateKeyPath:             "/etc/nginx/ssl/written.key",
		SSLCertificate:                    "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
		SSLCertificateKey:                 "-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----",
		AutoCert:                          1,
		ChallengeMethod:                   "dns01",
		Profile:                           "shortlived",
		KeyType:                           "EC256",
		IssueNodeID:                       7,
		SyncNodeIDs:                       []uint64{7, 8},
		DNSCredentialID:                   3,
		ACMEUserID:                        4,
		MustStaple:                        true,
		LegoDisableCNAMESupport:           true,
		DisableAuthoritativeNSPropagation: true,
		EnableCommonName:                  true,
		RevokeOld:                         true,
		AllowedRoots:                      []string{"/etc/nginx", "/etc/nginx/ssl"},
	}
}

// requireWriteRecord asserts the record fields and payload the adapter built.
func requireWriteRecord(t *testing.T, params map[string]any, want CertificateWrite) {
	t.Helper()
	record, ok := params["record"].(certnode.SeedCertificate)
	require.True(t, ok, "record parameter has type %T", params["record"])
	require.Equal(t, want.Name, record.Name)
	require.Equal(t, want.Domains, record.Domains)
	require.Equal(t, want.Filename, record.Filename)
	require.Equal(t, want.SSLCertificatePath, record.SSLCertificatePath)
	require.Equal(t, want.SSLCertificateKeyPath, record.SSLCertificateKeyPath)
	require.Equal(t, want.AutoCert, record.AutoCert)
	require.Equal(t, want.ChallengeMethod, record.ChallengeMethod)
	require.Equal(t, want.Profile, record.Profile)
	require.Equal(t, want.KeyType, record.KeyType)
	require.Equal(t, want.IssueNodeID, record.IssueNodeID)
	require.Equal(t, want.SyncNodeIDs, record.SyncNodeIDs)

	payload := record.Payload
	var dnsCredentialID, acmeUserID uint64
	require.NoError(t, json.Unmarshal(payload["dns_credential_id"], &dnsCredentialID))
	require.NoError(t, json.Unmarshal(payload["acme_user_id"], &acmeUserID))
	require.Equal(t, want.DNSCredentialID, dnsCredentialID)
	require.Equal(t, want.ACMEUserID, acmeUserID)
	for key, wantValue := range map[string]bool{
		"must_staple":                          want.MustStaple,
		"lego_disable_cname_support":           want.LegoDisableCNAMESupport,
		"disable_authoritative_ns_propagation": want.DisableAuthoritativeNSPropagation,
		"enable_common_name":                   want.EnableCommonName,
		"revoke_old":                           want.RevokeOld,
	} {
		var value bool
		require.NoError(t, json.Unmarshal(payload[key], &value), key)
		require.Equal(t, wantValue, value, key)
	}

	require.Equal(t, want.AllowedRoots, params["allowed_roots"])
	require.Equal(t, want.SSLCertificate, params["certificate_pem"])
	require.Equal(t, want.SSLCertificateKey, params["key_pem"])
}

func TestCreateMapsWriteRequestToNodeRecord(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, createResponse: certificateWriteEnvelope(t, 41, "written.example.com")}
	client := newTestClient(runner)
	request := sampleWriteRequest()

	certificate, err := client.Create(context.Background(), nil, nil, request)
	require.NoError(t, err)

	require.Equal(t, []string{nodeseed.ActionStatus, ActionCreate}, runner.actions)
	require.Equal(t, ModuleName, runner.names[1])
	require.Nil(t, runner.nodes[1], "the local full core dispatches without a node row")
	params := runner.params[1]
	require.Equal(t, nodeseed.LocalNodeKey, params["node_key"])
	require.NotContains(t, params, "legacy_id", "certs.create allocates the legacy id on the node")
	requireWriteRecord(t, params, request)

	require.Equal(t, uint64(41), certificate.ID)
	require.Equal(t, uint64(41), certificate.LegacyID)
	require.Equal(t, "uid-written", certificate.UID)
	require.Equal(t, nodeseed.LocalNodeKey, certificate.NodeKey)
	require.Equal(t, "written.example.com", certificate.Name)
	require.True(t, certificate.MustStaple)
	require.Equal(t, uint64(3), certificate.DNSCredentialID)
	require.Equal(t, uint64(4), certificate.ACMEUserID)
}

func TestCreateSeedsLocalNodeBeforeWriting(t *testing.T) {
	newControllerDB(t)
	runner := &fakeRunner{statusCount: 0, createResponse: certificateWriteEnvelope(t, 42, "seeded.example.com")}
	client := newTestClient(runner)

	_, err := client.Create(context.Background(), nil, nil, sampleWriteRequest())
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, nodeseed.ActionSeed, ActionCreate}, runner.actions)
}

func TestCreateOfRuntimeNodeUsesTheNode(t *testing.T) {
	node := runtimeNode(42)
	agent := &agentclient.Client{}
	request := sampleWriteRequest()
	request.IssueNodeID = node.ID
	runner := &fakeRunner{statusCount: 1, createResponse: certificateWriteEnvelope(t, 5, "runtime.example.com")}
	client := newTestClient(runner)

	certificate, err := client.Create(context.Background(), node, agent, request)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionCreate}, runner.actions)
	require.Same(t, node, runner.nodes[1])
	require.Same(t, agent, runner.clients[1])
	require.Equal(t, nodeseed.NodeKey(node.ID), runner.params[1]["node_key"])
	requireWriteRecord(t, runner.params[1], request)
	require.Equal(t, nodeseed.NodeKey(node.ID), certificate.NodeKey)
}

func TestUpdateMapsWriteRequestToNodeRecord(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, updateResponse: certificateWriteEnvelope(t, 41, "updated.example.com")}
	client := newTestClient(runner)
	request := sampleWriteRequest()

	certificate, err := client.Update(context.Background(), nil, nil, 41, request)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionUpdate}, runner.actions)
	params := runner.params[1]
	require.Equal(t, nodeseed.LocalNodeKey, params["node_key"])
	require.Equal(t, int64(41), params["legacy_id"])
	requireWriteRecord(t, params, request)
	require.Equal(t, uint64(41), certificate.LegacyID)
	require.Equal(t, "updated.example.com", certificate.Name)
}

func TestUpdateOfRuntimeNodeUsesTheNode(t *testing.T) {
	node := runtimeNode(42)
	agent := &agentclient.Client{}
	request := sampleWriteRequest()
	request.IssueNodeID = node.ID
	runner := &fakeRunner{statusCount: 1, updateResponse: certificateWriteEnvelope(t, 7, "runtime.example.com")}
	client := newTestClient(runner)

	certificate, err := client.Update(context.Background(), node, agent, 7, request)
	require.NoError(t, err)
	require.Same(t, node, runner.nodes[1])
	require.Same(t, agent, runner.clients[1])
	require.Equal(t, nodeseed.NodeKey(node.ID), runner.params[1]["node_key"])
	require.Equal(t, int64(7), runner.params[1]["legacy_id"])
	require.Equal(t, nodeseed.NodeKey(node.ID), certificate.NodeKey)
}

func TestUpdateRejectsInvalidLegacyID(t *testing.T) {
	for _, legacyID := range []uint64{0, math.MaxInt64 + 1} {
		runner := &fakeRunner{}
		client := newTestClient(runner)
		_, err := client.Update(context.Background(), nil, nil, legacyID, sampleWriteRequest())
		require.ErrorIs(t, err, ErrInvalidLegacyID)
		require.Empty(t, runner.actions)
	}
}

func TestUpdateReportsMissingRecord(t *testing.T) {
	runner := &fakeRunner{statusCount: 1}
	client := newTestClient(runner)
	_, err := client.Update(context.Background(), nil, nil, 99, sampleWriteRequest())
	require.ErrorIs(t, err, ErrNotFound)
}

func TestUpdateRejectsMismatchedLegacyID(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, updateResponse: certificateWriteEnvelope(t, 42, "other.example.com")}
	client := newTestClient(runner)
	_, err := client.Update(context.Background(), nil, nil, 41, sampleWriteRequest())
	require.ErrorContains(t, err, "returned certificate 42 for legacy id 41")
}

func TestCreateRejectsMalformedResponse(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, createResponse: []byte("not-json")}
	client := newTestClient(runner)
	_, err := client.Create(context.Background(), nil, nil, sampleWriteRequest())
	require.ErrorContains(t, err, "decode certificate create")
}

func TestCreateRejectsRecordWithoutLegacyID(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"ok":          true,
		"certificate": map[string]any{"uid": "uid-without-legacy", "name": "native"},
	})
	require.NoError(t, err)
	runner := &fakeRunner{statusCount: 1, createResponse: raw}
	client := newTestClient(runner)
	_, err = client.Create(context.Background(), nil, nil, sampleWriteRequest())
	require.ErrorContains(t, err, "without a legacy id")
}

func TestCreatePropagatesModuleFailure(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, createResponse: []byte(`{"ok":false,"error":"record.ssl_certificate_path is required"}`)}
	client := newTestClient(runner)
	_, err := client.Create(context.Background(), nil, nil, sampleWriteRequest())
	require.ErrorContains(t, err, "create certificate on node 0")
	require.ErrorContains(t, err, "ssl_certificate_path")
}

// TestSelfSignedWriteMapsSelfSignedConfig covers the self-signed share of the
// write mapping: auto_cert 3, an optional PEM pair left out of the metadata-only
// create and payload.self_signed_config carried into the record and mapped back
// into the response for the edit form.
func TestSelfSignedWriteMapsSelfSignedConfig(t *testing.T) {
	runner := &fakeRunner{statusCount: 1, createResponse: certificateWriteEnvelope(t, 51, "selfsigned.example.com")}
	client := newTestClient(runner)
	request := sampleWriteRequest()
	request.AutoCert = 3
	request.SSLCertificate = ""
	request.SSLCertificateKey = ""
	request.SelfSignedConfig = &SelfSignedConfig{
		IPAddresses:  []string{"127.0.0.1", "::1"},
		ValidityDays: 30,
	}

	certificate, err := client.Create(context.Background(), nil, nil, request)
	require.NoError(t, err)

	params := runner.params[1]
	record, ok := params["record"].(certnode.SeedCertificate)
	require.True(t, ok, "record parameter has type %T", params["record"])
	require.Equal(t, 3, record.AutoCert)
	require.NotContains(t, params, "certificate_pem", "a metadata-only create must not carry a PEM pair")
	require.NotContains(t, params, "key_pem", "a metadata-only create must not carry a PEM pair")

	var config SelfSignedConfig
	require.NoError(t, json.Unmarshal(record.Payload["self_signed_config"], &config))
	require.Equal(t, []string{"127.0.0.1", "::1"}, config.IPAddresses)
	require.Equal(t, 30, config.ValidityDays)

	require.NotNil(t, certificate.SelfSignedConfig)
	require.Equal(t, []string{"127.0.0.1"}, certificate.SelfSignedConfig.IPAddresses)
	require.Equal(t, 30, certificate.SelfSignedConfig.ValidityDays)
}

// TestOrdinaryWriteKeepsSelfSignedConfig pins the optional key: an ordinary
// ACME write leaves payload.self_signed_config out so a node update keeps the
// stored self-signed parameters of the record.
func TestOrdinaryWriteKeepsSelfSignedConfig(t *testing.T) {
	request := sampleWriteRequest()
	request.SelfSignedConfig = nil
	require.NotContains(t, certificateWritePayload(request), "self_signed_config")
}

// TestCreateOfNilClientRejects pins the nil guard of the adapter.
func TestCreateOfNilClientRejects(t *testing.T) {
	var client *Client
	_, err := client.Create(context.Background(), nil, nil, sampleWriteRequest())
	require.Error(t, err)
	_, err = client.Update(context.Background(), nil, nil, 1, sampleWriteRequest())
	require.Error(t, err)
}
