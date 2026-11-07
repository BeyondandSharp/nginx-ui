package storage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/stretchr/testify/require"
)

func gatewayFixture(t *testing.T) (*Gateway, []byte) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	broker := NewBroker()
	require.NoError(t, broker.Register(NewMemoryProvider("demo/items")))
	broker.Grant("artifact", "demo/items")
	key, err := NewKey()
	require.NoError(t, err)
	return NewGateway(broker, key), key
}

func gatewayServer(t *testing.T, gateway *Gateway) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(GatewayPath, gateway)
	mux.Handle(RefreshPath, http.HandlerFunc(gateway.ServeRefreshHTTP))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestGatewayArtifactRoundTrip(t *testing.T) {
	gateway, key := gatewayFixture(t)
	server := gatewayServer(t, gateway)
	token, err := IssueToken(key, Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items"},
		ExpiresAt: time.Now().Add(time.Minute).Unix(),
	})
	require.NoError(t, err)
	client, err := modulekit.Storage(server.URL+GatewayPath, token)
	require.NoError(t, err)

	ctx := context.Background()
	created, err := client.Put(ctx, storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"name":"artifact"}`),
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), created.Version)

	got, err := client.Get(ctx, "demo/items", created.ID)
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"artifact"}`, string(got.Data))

	page, err := client.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Len(t, page.Records, 1)
	count, err := client.Count(ctx, storageapi.Query{Collection: "demo/items"})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	require.NoError(t, client.Delete(ctx, "demo/items", created.ID, nil))
	_, err = client.Get(ctx, "demo/items", created.ID)
	require.Equal(t, storageapi.CodeNotFound, asStorageError(t, err).Code)
}

func TestGatewayEnforcesTokenScope(t *testing.T) {
	gateway, key := gatewayFixture(t)
	server := gatewayServer(t, gateway)
	ctx := context.Background()

	// A token without the collection cannot read it, even though the broker
	// would grant the module.
	token, err := IssueToken(key, Scope{Module: "artifact", ExpiresAt: time.Now().Add(time.Minute).Unix()})
	require.NoError(t, err)
	client, err := modulekit.Storage(server.URL+GatewayPath, token)
	require.NoError(t, err)
	_, err = client.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.Equal(t, storageapi.CodeDenied, asStorageError(t, err).Code)

	// A token for another module does not inherit the artifact grants.
	other, err := IssueToken(key, Scope{
		Module: "other", Collections: []storageapi.Collection{"demo/items"},
		ExpiresAt: time.Now().Add(time.Minute).Unix(),
	})
	require.NoError(t, err)
	otherClient, err := modulekit.Storage(server.URL+GatewayPath, other)
	require.NoError(t, err)
	_, err = otherClient.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.Equal(t, storageapi.CodeDenied, asStorageError(t, err).Code)
}

func TestGatewayRejectsExpiredAndTamperedTokens(t *testing.T) {
	gateway, key := gatewayFixture(t)
	server := gatewayServer(t, gateway)
	ctx := context.Background()

	expired, err := IssueToken(key, Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items"},
		ExpiresAt: time.Now().Add(-time.Minute).Unix(),
	})
	require.NoError(t, err)
	client, err := modulekit.Storage(server.URL+GatewayPath, expired)
	require.NoError(t, err)
	_, err = client.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "expired")

	valid, err := IssueToken(key, Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items"},
		ExpiresAt: time.Now().Add(time.Minute).Unix(),
	})
	require.NoError(t, err)
	index := len(valid) / 2
	replacement := "A"
	if valid[index:index+1] == "A" {
		replacement = "B"
	}
	tampered := valid[:index] + replacement + valid[index+1:]
	client, err = modulekit.Storage(server.URL+GatewayPath, tampered)
	require.NoError(t, err)
	_, err = client.List(ctx, storageapi.Query{Collection: "demo/items"})
	require.Error(t, err)
	require.Contains(t, err.Error(), "signature")
}

func TestGatewayEnvCarriesScope(t *testing.T) {
	gateway, key := gatewayFixture(t)
	scope := Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items", "demo/other"},
		Secrets: true, NodeID: 3, ExpiresAt: time.Now().Add(time.Minute).Unix(),
	}
	env, err := gateway.Env("http://127.0.0.1:1/request", scope)
	require.NoError(t, err)
	require.Equal(t, "demo/items,demo/other", env[EnvCollections])
	verified, err := VerifyToken(key, env[EnvToken], time.Now())
	require.NoError(t, err)
	require.Equal(t, "artifact", verified.Module)
	require.Equal(t, uint64(3), verified.NodeID)
	require.True(t, verified.Secrets)
}

func TestModulekitStorageFromEnv(t *testing.T) {
	gateway, key := gatewayFixture(t)
	server := gatewayServer(t, gateway)
	token, err := IssueToken(key, Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items"},
		ExpiresAt: time.Now().Add(time.Minute).Unix(),
	})
	require.NoError(t, err)
	t.Setenv("NGINX_UI_STORAGE_ENDPOINT", server.URL+GatewayPath)
	t.Setenv("NGINX_UI_STORAGE_TOKEN", token)
	t.Setenv("NGINX_UI_STORAGE_COLLECTIONS", "demo/items")

	client, err := modulekit.StorageFromEnv()
	require.NoError(t, err)
	_, err = client.Put(context.Background(), storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"n":1}`),
	})
	require.NoError(t, err)
	collections := modulekit.StorageCollections()
	require.Len(t, collections, 1)
	require.True(t, strings.HasPrefix(string(collections[0]), "demo/"))
}

func TestGatewayRefreshTokenIssuesAccess(t *testing.T) {
	gateway, key := gatewayFixture(t)
	server := gatewayServer(t, gateway)
	refreshToken, err := IssueToken(key, Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items"},
		Kind: "refresh", ExpiresAt: time.Now().Add(time.Minute).Unix(),
	})
	require.NoError(t, err)

	httpRequest, err := http.NewRequest(http.MethodPost, server.URL+RefreshPath, nil)
	require.NoError(t, err)
	httpRequest.Header.Set("Authorization", "Bearer "+refreshToken)
	response, err := http.DefaultClient.Do(httpRequest)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	var payload struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expires_at"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&payload))
	require.NotEmpty(t, payload.Token)
	verified, err := VerifyToken(key, payload.Token, time.Now())
	require.NoError(t, err)
	require.Equal(t, "access", verified.Kind)
	require.Equal(t, "artifact", verified.Module)

	// An access token cannot refresh itself.
	httpRequest, _ = http.NewRequest(http.MethodPost, server.URL+RefreshPath, nil)
	httpRequest.Header.Set("Authorization", "Bearer "+payload.Token)
	response, err = http.DefaultClient.Do(httpRequest)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusUnauthorized, response.StatusCode)
}

func TestModulekitAutoRefreshesExpiredAccess(t *testing.T) {
	gateway, key := gatewayFixture(t)
	server := gatewayServer(t, gateway)
	expiredAccess, err := IssueToken(key, Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items"},
		Kind: "access", ExpiresAt: time.Now().Add(-time.Minute).Unix(),
	})
	require.NoError(t, err)
	refreshToken, err := IssueToken(key, Scope{
		Module: "artifact", Collections: []storageapi.Collection{"demo/items"},
		Kind: "refresh", ExpiresAt: time.Now().Add(time.Minute).Unix(),
	})
	require.NoError(t, err)

	client, err := modulekit.StorageWithRefresh(server.URL+GatewayPath, expiredAccess, refreshToken)
	require.NoError(t, err)
	created, err := client.Put(context.Background(), storageapi.Record{
		Collection: "demo/items", Data: json.RawMessage(`{"n":1}`),
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), created.Version)
}
