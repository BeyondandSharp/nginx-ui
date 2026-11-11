package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/modules/certstore/nodeseed"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/stretchr/testify/require"
)

// autoCertRecord builds one certs.list record of the auto-cert scan.
func autoCertRecord(index int) map[string]any {
	return map[string]any{
		"uid":       fmt.Sprintf("uid-%03d", index),
		"name":      fmt.Sprintf("auto-%03d", index),
		"filename":  fmt.Sprintf("auto-%03d.conf", index),
		"domains":   []string{fmt.Sprintf("auto-%03d.example.com", index)},
		"auto_cert": model.AutoCertEnabled,
		"legacy_id": index + 1,
		"payload": map[string]any{
			"legacy_id":         index + 1,
			"acme_user_id":      4,
			"dns_credential_id": 3,
		},
	}
}

// autoCertPage encodes a certs.list page of auto-cert records.
func autoCertPage(t *testing.T, records []map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"ok": true, "certificates": records})
	require.NoError(t, err)
	return raw
}

func TestListAutoCertPagesThroughNodeRecords(t *testing.T) {
	firstPage := make([]map[string]any, 0, autoCertScanPageSize)
	for index := 0; index < autoCertScanPageSize; index++ {
		firstPage = append(firstPage, autoCertRecord(index))
	}
	secondPage := []map[string]any{autoCertRecord(autoCertScanPageSize), autoCertRecord(autoCertScanPageSize + 1)}
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{autoCertPage(t, firstPage), autoCertPage(t, secondPage)},
	}
	client := newTestClient(runner)

	certificates, err := client.ListAutoCert(context.Background(), nil, nil)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionList, ActionList}, runner.actions)
	require.Len(t, certificates, autoCertScanPageSize+2)

	for index, params := range []map[string]any{runner.params[1], runner.params[2]} {
		require.Equal(t, nodeseed.LocalNodeKey, params["node_key"])
		require.Equal(t, autoCertScanPageSize, params["limit"])
		require.Equal(t, index*autoCertScanPageSize, params["offset"])
		require.Equal(t, model.AutoCertEnabled, params["auto_cert"])
		require.NotContains(t, params, "name_like")
	}

	first := certificates[0]
	require.EqualValues(t, 1, first.LegacyID)
	require.Equal(t, "uid-000", first.UID)
	require.Equal(t, "auto-000.conf", first.Filename)
	require.Equal(t, []string{"auto-000.example.com"}, first.Domains)
	require.Equal(t, model.AutoCertEnabled, first.AutoCert)
	// The renewal capability references come from the record payload.
	require.EqualValues(t, 4, first.ACMEUserID)
	require.EqualValues(t, 3, first.DNSCredentialID)
	require.Equal(t, nodeseed.LocalNodeKey, first.NodeKey)

	last := certificates[len(certificates)-1]
	require.EqualValues(t, autoCertScanPageSize+2, last.LegacyID)
	require.Equal(t, fmt.Sprintf("uid-%03d", autoCertScanPageSize+1), last.UID)
}

func TestListAutoCertReadsRuntimeNode(t *testing.T) {
	node := runtimeNode(7)
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{autoCertPage(t, []map[string]any{autoCertRecord(0)})},
	}
	client := newTestClient(runner)

	certificates, err := client.ListAutoCert(context.Background(), node, nil)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionList}, runner.actions)
	require.Same(t, node, runner.nodes[1])
	require.Equal(t, "7", runner.params[1]["node_key"])
	require.Equal(t, model.AutoCertEnabled, runner.params[1]["auto_cert"])
	require.Len(t, certificates, 1)
	require.Equal(t, "7", certificates[0].NodeKey)
}

func TestListAutoCertStopsAtFirstPartialPage(t *testing.T) {
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{autoCertPage(t, []map[string]any{autoCertRecord(0)})},
	}
	client := newTestClient(runner)

	_, err := client.ListAutoCert(context.Background(), nil, nil)
	require.NoError(t, err)
	require.Equal(t, []string{nodeseed.ActionStatus, ActionList}, runner.actions, "a partial page ends the scan")
}

func TestListAutoCertIgnoresDisabledRecords(t *testing.T) {
	autoCert := autoCertRecord(0)
	disabled := autoCertRecord(1)
	disabled["auto_cert"] = model.AutoCertDisabled
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{autoCertPage(t, []map[string]any{autoCert, disabled})},
	}
	client := newTestClient(runner)

	certificates, err := client.ListAutoCert(context.Background(), nil, nil)
	require.NoError(t, err)
	require.Len(t, certificates, 1)
	require.Equal(t, "uid-000", certificates[0].UID)
}

func TestListAutoCertBoundsTheScan(t *testing.T) {
	page := make([]map[string]any, 0, autoCertScanPageSize)
	for index := 0; index < autoCertScanPageSize; index++ {
		page = append(page, autoCertRecord(index))
	}
	runner := &fakeRunner{statusCount: 1, listResponses: [][]byte{autoCertPage(t, page)}}
	client := newTestClient(runner)

	certificates, err := client.ListAutoCert(context.Background(), nil, nil)
	require.ErrorIs(t, err, ErrAutoCertScanLimit)
	require.Nil(t, certificates)
	require.Len(t, runner.actions, 1+maxAutoCertScanPages)
}

func TestListAutoCertReportsModuleFailure(t *testing.T) {
	runner := &fakeRunner{
		statusCount:   1,
		listResponses: [][]byte{[]byte(`{"ok":false,"error":"module is unavailable"}`)},
	}
	client := newTestClient(runner)

	_, err := client.ListAutoCert(context.Background(), nil, nil)
	require.ErrorContains(t, err, "module is unavailable")
	require.Equal(t, []string{nodeseed.ActionStatus, ActionList}, runner.actions)
}

func TestListAutoCertRejectsNilClient(t *testing.T) {
	var client *Client
	_, err := client.ListAutoCert(context.Background(), nil, nil)
	require.ErrorContains(t, err, "nil")
}
