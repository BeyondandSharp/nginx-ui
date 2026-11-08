//go:build unembed

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/builtinmodules"
	internalmcp "github.com/0xJacky/Nginx-UI/internal/mcp"
	notifystore "github.com/0xJacky/Nginx-UI/internal/modules/notify/store"
	"github.com/0xJacky/Nginx-UI/internal/notification"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	internaluser "github.com/0xJacky/Nginx-UI/internal/user"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	cosyRouter "github.com/uozi-tech/cosy/router"
)

type notifyTestEnvironment struct {
	user       *model.User
	token      string
	readToken  string
	writeToken string
}

// setupNotifyExternalization prepares the database, the core-owned notify
// storage providers and the notify artifact. The kernel bootstrap registers
// the providers on a real core; tests do the same explicitly because they do
// not run the boot sequence.
func setupNotifyExternalization(t *testing.T) *notifyTestEnvironment {
	t.Helper()
	originalCryptoSecret := settings.CryptoSettings.Secret
	originalInstanceID := settings.NodeSettings.InstanceID
	t.Cleanup(func() {
		settings.CryptoSettings.Secret = originalCryptoSecret
		settings.NodeSettings.InstanceID = originalInstanceID
	})
	settings.CryptoSettings.Secret = "notify-externalization-test-verifier-key"
	settings.NodeSettings.InstanceID = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	currentUser := setupRouterTestEnvironment(t)
	database := model.UseDB()
	require.NoError(t, database.AutoMigrate(
		&model.Notification{}, &model.ExternalNotify{}, &model.MCPServiceToken{},
	))
	require.NoError(t, notifystore.Initialize(database, storage.DefaultBroker()))
	InstallArtifactModule(t, "notify")

	payload, err := internaluser.GenerateJWT(currentUser)
	require.NoError(t, err)
	_, readToken, err := internalmcp.CreateServiceToken(
		"notify-reader", []string{model.APITokenScopeRead}, nil, currentUser.ID,
	)
	require.NoError(t, err)
	_, writeToken, err := internalmcp.CreateServiceToken(
		"notify-writer", []string{model.APITokenScopeWrite}, nil, currentUser.ID,
	)
	require.NoError(t, err)
	return &notifyTestEnvironment{
		user: currentUser, token: payload.Token,
		readToken: readToken, writeToken: writeToken,
	}
}

// notifyRequest re-initializes the router for every call, like the license
// matrix does, so an asynchronous audit callback cannot retain a pooled Gin
// context from an earlier request.
func notifyRequest(t *testing.T, method, path string, body []byte, token string) *httptest.ResponseRecorder {
	t.Helper()
	cosyRouter.Init()
	InitRouter()
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response := httptest.NewRecorder()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	return response
}

func notifyJSON(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload), response.Body.String())
	return payload
}

// TestNotifyModuleIsListedAsAnExternalModule checks that the Plugin Host
// registry reports the notify artifact instead of a builtin.
func TestNotifyModuleIsListedAsAnExternalModule(t *testing.T) {
	env := setupNotifyExternalization(t)
	for _, module := range builtinmodules.All() {
		require.NotEqual(t, "notify", module.Manifest().Name, "notify is still compiled into the core")
	}
	response := notifyRequest(t, http.MethodGet, "/api/plugins", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var payload struct {
		Plugins []struct {
			Manifest struct {
				Name         string   `json:"name"`
				Builtin      bool     `json:"builtin"`
				Permissions  []string `json:"permissions"`
				Capabilities []string `json:"capabilities"`
			} `json:"manifest"`
			Enabled bool `json:"enabled"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payload))
	found := false
	for _, plugin := range payload.Plugins {
		if plugin.Manifest.Name != "notify" {
			continue
		}
		found = true
		require.False(t, plugin.Manifest.Builtin, "notify is still compiled into the core")
		require.True(t, plugin.Enabled)
		require.Contains(t, plugin.Manifest.Permissions, "database")
		require.Contains(t, plugin.Manifest.Permissions, "secrets")
		require.Contains(t, plugin.Manifest.Capabilities, "store:notify/notifications")
		require.Contains(t, plugin.Manifest.Capabilities, "store:notify/channels")
	}
	require.True(t, found, "the notify artifact is not registered")

	// The navigation endpoint attributes the notifications page to the
	// artifact, so the frontend gates the page on the module being installed.
	response = notifyRequest(t, http.MethodGet, "/api/modules/navigation", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var navigation struct {
		Pages []struct {
			Path                string   `json:"path"`
			Module              string   `json:"module"`
			Enabled             bool     `json:"enabled"`
			MissingCapabilities []string `json:"missing_capabilities"`
		} `json:"pages"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &navigation))
	found = false
	for _, page := range navigation.Pages {
		if page.Path != "/notifications" {
			continue
		}
		found = true
		require.Equal(t, "notify", page.Module)
		require.True(t, page.Enabled)
		// Store grants are served by the core storage host, so the page must
		// not warn that its collections are unavailable.
		require.Empty(t, page.MissingCapabilities)
	}
	require.True(t, found, "the notifications page is not attributed to the notify artifact")
}

// TestNotificationRoutesThroughArtifact covers authentication, the page shape
// and deletion of the migrated notification API.
func TestNotificationRoutesThroughArtifact(t *testing.T) {
	env := setupNotifyExternalization(t)
	created := &model.Notification{
		Type: model.NotificationInfo, Title: "artifact list", Content: "body", URL: "#/notifications",
	}
	require.NoError(t, notifystore.Create(context.Background(), created))

	response := notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var list struct {
		Data []struct {
			ID      uint64 `json:"id"`
			Type    int    `json:"type"`
			Title   string `json:"title"`
			Content string `json:"content"`
			URL     string `json:"url"`
		} `json:"data"`
		Pagination struct {
			Total       int64 `json:"total"`
			PerPage     int   `json:"per_page"`
			CurrentPage int   `json:"current_page"`
			TotalPages  int64 `json:"total_pages"`
		} `json:"pagination"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &list))
	require.Equal(t, int64(1), list.Pagination.Total)
	require.Equal(t, 1, list.Pagination.CurrentPage)
	require.Equal(t, int64(1), list.Pagination.TotalPages)
	require.Len(t, list.Data, 1)
	require.Equal(t, created.ID, list.Data[0].ID)
	require.Equal(t, "artifact list", list.Data[0].Title)
	require.Equal(t, "#/notifications", list.Data[0].URL)

	response = notifyRequest(t, http.MethodGet, "/api/notifications/"+strconv.FormatUint(created.ID, 10), nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "body", notifyJSON(t, response)["content"])

	// Notification deletes keep the builtin policy: they only require an
	// authenticated caller and add no interactive-user or secure-session
	// step-up gate. A write-scoped service token and an administrator with
	// two-factor enabled but no secure session both delete successfully. A
	// read-only service token is still rejected by AuthRequired, which demands
	// the write scope for every unsafe method; that was true of the builtin
	// routes as well.
	response = notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.readToken)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	response = notifyRequest(t, http.MethodDelete, "/api/notifications/"+strconv.FormatUint(created.ID, 10), nil, env.writeToken)
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	require.Empty(t, response.Body)

	second := &model.Notification{Type: model.NotificationWarning, Title: "delete as admin", Content: "body"}
	require.NoError(t, notifystore.Create(context.Background(), second))
	twoFactor := &model.User{
		Model: model.Model{ID: 200}, Name: "notify-delete-two-factor", Status: true, OTPSecret: []byte("enabled"),
	}
	require.NoError(t, model.UseDB().Create(twoFactor).Error)
	twoFactorPayload, err := internaluser.GenerateJWT(twoFactor)
	require.NoError(t, err)
	response = notifyRequest(t, http.MethodDelete, "/api/notifications/"+strconv.FormatUint(second.ID, 10), nil, twoFactorPayload.Token)
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())

	response = notifyRequest(t, http.MethodDelete, "/api/notifications/"+strconv.FormatUint(created.ID, 10), nil, env.readToken)
	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())

	response = notifyRequest(t, http.MethodGet, "/api/notifications/"+strconv.FormatUint(created.ID, 10), nil, env.token)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())

	require.NoError(t, notifystore.Create(context.Background(), &model.Notification{
		Type: model.NotificationWarning, Title: "clear me", Content: "body",
	}))
	response = notifyRequest(t, http.MethodDelete, "/api/notifications", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"message":"ok"}`, response.Body.String())

	items, total, err := notifystore.List(context.Background(), 1, 10, nil)
	require.NoError(t, err)
	require.Zero(t, total)
	require.Empty(t, items)
}

// TestNotificationRoutesRejectAnonymousAndInvalidTokens keeps the
// authentication boundary of the migrated prefix.
func TestNotificationRoutesRejectAnonymousAndInvalidTokens(t *testing.T) {
	setupNotifyExternalization(t)
	for _, token := range []string{"", "not-a-valid-credential"} {
		for _, target := range []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/notifications"},
			{http.MethodDelete, "/api/notifications"},
			{http.MethodDelete, "/api/notifications/1"},
		} {
			response := notifyRequest(t, target.method, target.path, nil, token)
			require.Equal(t, http.StatusForbidden, response.Code,
				"%s %s: %s", target.method, target.path, response.Body.String())
			require.JSONEq(t, `{"message":"Authorization failed"}`, response.Body.String())
		}
	}
}

// TestChannelRoutesThroughArtifact covers the migrated channel CRUD, the
// interactive and secure-session guards and read-only token redaction.
func TestChannelRoutesThroughArtifact(t *testing.T) {
	env := setupNotifyExternalization(t)

	response := notifyRequest(t, http.MethodPost, "/api/external_notifies",
		[]byte(`{"type":"telegram","language":"en","config":{"bot_token":"secret-token"},"enabled":true}`), env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	created := notifyJSON(t, response)
	id := strconv.FormatUint(uint64(created["id"].(float64)), 10)
	require.NotEmpty(t, id)

	// The list and detail responses carry the configuration for an
	// administrative caller.
	response = notifyRequest(t, http.MethodGet, "/api/external_notifies", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var list struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &list))
	require.Len(t, list.Data, 1)
	require.Equal(t, "secret-token", list.Data[0]["config"].(map[string]any)["bot_token"])

	response = notifyRequest(t, http.MethodGet, "/api/external_notifies/"+id, nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "secret-token", notifyJSON(t, response)["config"].(map[string]any)["bot_token"])

	// A read-only service token keeps the keys but loses the values.
	response = notifyRequest(t, http.MethodGet, "/api/external_notifies/"+id, nil, env.readToken)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, settings.RedactedSensitiveValue,
		notifyJSON(t, response)["config"].(map[string]any)["bot_token"])
	response = notifyRequest(t, http.MethodGet, "/api/external_notifies", nil, env.readToken)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &list))
	require.Equal(t, settings.RedactedSensitiveValue,
		list.Data[0]["config"].(map[string]any)["bot_token"])

	// The frontend useCurdApi updates through PUT; POST and PATCH stay
	// accepted for older clients.
	for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodPatch} {
		response = notifyRequest(t, method, "/api/external_notifies/"+id,
			[]byte(`{"description":"updated","enabled":false}`), env.token)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		updated := notifyJSON(t, response)
		require.Equal(t, "updated", updated["description"])
		require.Equal(t, false, updated["enabled"])
	}

	// Mutations require an interactive administrator: a write-scoped service
	// token is rejected by the group route guard.
	response = notifyRequest(t, http.MethodPost, "/api/external_notifies",
		[]byte(`{"type":"telegram","language":"en","config":{},"enabled":true}`), env.writeToken)
	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())

	// A two-factor administrator also needs a verified secure session.
	twoFactor := &model.User{
		Model: model.Model{ID: 200}, Name: "notify-two-factor", Status: true, OTPSecret: []byte("enabled"),
	}
	require.NoError(t, model.UseDB().Create(twoFactor).Error)
	twoFactorPayload, err := internaluser.GenerateJWT(twoFactor)
	require.NoError(t, err)
	response = notifyRequest(t, http.MethodPost, "/api/external_notifies/"+id,
		[]byte(`{"description":"without secure session"}`), twoFactorPayload.Token)
	require.Equal(t, http.StatusUnauthorized, response.Code, response.Body.String())
	secureSessionID := internaluser.SetSecureSessionID(twoFactor.ID)
	request := httptest.NewRequest(http.MethodPost, "/api/external_notifies/"+id,
		bytes.NewBufferString(`{"description":"with secure session"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+twoFactorPayload.Token)
	request.Header.Set("X-Secure-Session-ID", secureSessionID)
	response = httptest.NewRecorder()
	cosyRouter.Init()
	InitRouter()
	cosyRouter.GetEngine().ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	response = notifyRequest(t, http.MethodDelete, "/api/external_notifies/"+id, nil, env.token)
	require.Equal(t, http.StatusNoContent, response.Code, response.Body.String())
	response = notifyRequest(t, http.MethodGet, "/api/external_notifies/"+id, nil, env.token)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
}

// TestChannelSecretsRequireTheStorageGrant proves that the configuration only
// leaves the provider for a caller with the secrets permission.
func TestChannelSecretsRequireTheStorageGrant(t *testing.T) {
	setupNotifyExternalization(t)
	created, err := notifystore.PutChannel(context.Background(), &model.ExternalNotify{
		Type: "telegram", Language: "en", Config: map[string]string{"bot_token": "stored"}, Enabled: true,
	})
	require.NoError(t, err)
	stored, err := notifystore.GetChannel(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, "stored", stored.Config["bot_token"])

	client, err := storage.DefaultBroker().Client("notify-without-secrets",
		[]storageapi.Collection{notifystore.ChannelCollection})
	require.NoError(t, err)
	page, err := client.List(context.Background(), storageapi.Query{Collection: notifystore.ChannelCollection})
	require.NoError(t, err)
	require.NotEmpty(t, page.Records)
	for _, record := range page.Records {
		require.Empty(t, record.Secrets, "a caller without the secrets grant received configuration")
	}
}

// TestNotifyModuleLifecycle covers disable, enable, remove, purge and
// reinstall. The artifact serves the migrated prefixes; a missing artifact is
// a 404 rather than a fallback to a compiled handler.
func TestNotifyModuleLifecycle(t *testing.T) {
	env := setupNotifyExternalization(t)
	notificationsStatus := func() int {
		return notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.token).Code
	}
	require.Equal(t, http.StatusOK, notificationsStatus())

	response := notifyRequest(t, http.MethodPost, "/api/plugins/notify/disable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, notificationsStatus())

	response = notifyRequest(t, http.MethodPost, "/api/plugins/notify/enable", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusOK, notificationsStatus())

	response = notifyRequest(t, http.MethodDelete, "/api/plugins/notify", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, notificationsStatus())
	response = notifyRequest(t, http.MethodGet, "/api/external_notifies", nil, env.token)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())

	InstallArtifactModule(t, "notify")
	require.Equal(t, http.StatusOK, notificationsStatus())

	response = notifyRequest(t, http.MethodDelete, "/api/plugins/notify?purge=true", nil, env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, http.StatusNotFound, notificationsStatus())

	InstallArtifactModule(t, "notify")
	require.Equal(t, http.StatusOK, notificationsStatus())
}

// TestNotificationDeliverySurvivesModuleRemoval proves the core keeps the
// notify storage providers and delivery after the artifact is uninstalled.
func TestNotificationDeliverySurvivesModuleRemoval(t *testing.T) {
	env := setupNotifyExternalization(t)
	const notifierType = "notify-delivery-test"
	delivered := make(chan *model.ExternalNotify, 1)
	notification.RegisterExternalNotifier(notifierType, func(
		_ context.Context, channel *model.ExternalNotify, _ *notification.ExternalMessage,
	) error {
		select {
		case delivered <- channel:
		default:
		}
		return nil
	})

	response := notifyRequest(t, http.MethodPost, "/api/external_notifies",
		[]byte(`{"type":"`+notifierType+`","language":"en","config":{"url":"https://example.com"},"enabled":true}`),
		env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	UninstallArtifactModule(t, "notify")
	response = notifyRequest(t, http.MethodGet, "/api/notifications", nil, env.token)
	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())

	notification.Info("delivery after removal", "the core still delivers", nil)

	select {
	case channel := <-delivered:
		require.Equal(t, notifierType, channel.Type)
	case <-time.After(5 * time.Second):
		t.Fatal("the core did not deliver a notification after the artifact was removed")
	}

	// The core writer still stores notifications through the provider.
	items, total, err := notifystore.List(context.Background(), 1, 10, nil)
	require.NoError(t, err)
	require.NotZero(t, total)
	require.NotEmpty(t, items)
}

// TestNotifyChannelMutationsRejectServiceTokens keeps the interactive-user
// guard on every external_notifies mutation and on the core-owned test route.
// Notification deletes intentionally carry no such gate; they are covered by
// TestNotificationRoutesThroughArtifact.
func TestNotifyChannelMutationsRejectServiceTokens(t *testing.T) {
	env := setupNotifyExternalization(t)
	for _, target := range []struct {
		method string
		path   string
		body   []byte
	}{
		{http.MethodPost, "/api/external_notifies", []byte(`{"type":"x","language":"en","config":{}}`)},
		{http.MethodPost, "/api/external_notifies/1", []byte(`{}`)},
		{http.MethodPut, "/api/external_notifies/1", []byte(`{}`)},
		{http.MethodPatch, "/api/external_notifies/1", []byte(`{}`)},
		{http.MethodDelete, "/api/external_notifies/1", nil},
		{http.MethodPost, "/api/external_notifies/test", []byte(`{"type":"x","language":"en","config":{}}`)},
	} {
		// A write-scoped token passes authentication and is stopped by the
		// interactive-user guard.
		response := notifyRequest(t, target.method, target.path, target.body, env.writeToken)
		require.Equal(t, http.StatusForbidden, response.Code,
			"%s %s: %s", target.method, target.path, response.Body.String())
	}
}

// TestTestMessageRouteStaysInCoreWhenModuleMissing proves the delivery route
// is core-owned: it still answers with the artifact uninstalled, which would
// be a 404 if the module dispatch owned the prefix.
func TestTestMessageRouteStaysInCoreWhenModuleMissing(t *testing.T) {
	env := setupNotifyExternalization(t)
	const notifierType = "notify-test-message"
	notification.RegisterExternalNotifier(notifierType, func(
		_ context.Context, _ *model.ExternalNotify, _ *notification.ExternalMessage,
	) error {
		return nil
	})
	UninstallArtifactModule(t, "notify")
	response := notifyRequest(t, http.MethodPost, "/api/external_notifies/test",
		[]byte(`{"type":"`+notifierType+`","language":"en","config":{"url":"https://example.com"}}`), env.token)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.JSONEq(t, `{"message":"ok"}`, response.Body.String())
}
