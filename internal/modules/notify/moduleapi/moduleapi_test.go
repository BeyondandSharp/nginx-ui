package moduleapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/modules/notify/moduleapi"
	notifystore "github.com/0xJacky/Nginx-UI/internal/modules/notify/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const testModule = "notify"

// newTestServer builds an in-process storage broker with the grants the notify
// manifest declares and returns a server over it.
func newTestServer(t *testing.T) (*moduleapi.Server, *storage.Broker) {
	t.Helper()
	t.Setenv("NGINX_UI_MODULE_AUDIT_PATH", filepath.Join(t.TempDir(), "module-audit.jsonl"))
	previousSecret := settings.CryptoSettings.Secret
	settings.CryptoSettings.Secret = "notify-module-api-test"
	t.Cleanup(func() { settings.CryptoSettings.Secret = previousSecret })

	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	broker := storage.NewBroker()
	require.NoError(t, notifystore.Initialize(db, broker))
	broker.Grant(testModule, notifystore.Collection, notifystore.ChannelCollection)
	broker.GrantSecrets(testModule)
	client, err := broker.Client(testModule, nil)
	require.NoError(t, err)
	return moduleapi.New(client), broker
}

func serve(t *testing.T, server *moduleapi.Server, method, path, query, body string) moduleapi.Response {
	t.Helper()
	return server.Serve(context.Background(), moduleapi.Params{
		Method: method, Path: path, Query: query, Body: body,
	})
}

type paginationShape struct {
	Total       int64 `json:"total"`
	PerPage     int   `json:"per_page"`
	CurrentPage int   `json:"current_page"`
	TotalPages  int64 `json:"total_pages"`
}

func decodeList(t *testing.T, response moduleapi.Response) ([]map[string]any, paginationShape) {
	t.Helper()
	var payload struct {
		Data       []map[string]any `json:"data"`
		Pagination paginationShape  `json:"pagination"`
	}
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	require.NoError(t, json.Unmarshal(response.Body, &payload))
	return payload.Data, payload.Pagination
}

func createNotification(t *testing.T, title string, notificationType model.NotificationType) *model.Notification {
	t.Helper()
	item := &model.Notification{
		Type: notificationType, Title: title, Content: title + " content", URL: "#/notifications",
	}
	require.NoError(t, notifystore.Create(context.Background(), item))
	return item
}

func TestNotificationListGetDeleteShapes(t *testing.T) {
	server, _ := newTestServer(t)
	first := createNotification(t, "first", model.NotificationInfo)
	second := createNotification(t, "second", model.NotificationError)
	third := createNotification(t, "third", model.NotificationInfo)

	items, page := decodeList(t, serve(t, server, http.MethodGet, "/api/notifications", "page=1&page_size=2", ""))
	require.Equal(t, int64(3), page.Total)
	require.Equal(t, 2, page.PerPage)
	require.Equal(t, 1, page.CurrentPage)
	require.Equal(t, int64(2), page.TotalPages)
	require.Len(t, items, 2)
	require.EqualValues(t, third.ID, items[0]["id"])
	require.EqualValues(t, second.ID, items[1]["id"])
	require.EqualValues(t, model.NotificationInfo, items[0]["type"])
	require.Equal(t, "third", items[0]["title"])
	require.Contains(t, items[0], "created_at")
	require.Contains(t, items[0], "updated_at")

	items, page = decodeList(t, serve(t, server, http.MethodGet, "/api/notifications", "page=2&page_size=2", ""))
	require.Len(t, items, 1)
	require.EqualValues(t, first.ID, items[0]["id"])
	require.Equal(t, 2, page.CurrentPage)

	// The type filter is provider-side and keeps the same page shape.
	items, page = decodeList(t, serve(t, server, http.MethodGet, "/api/notifications",
		"type="+strconv.Itoa(int(model.NotificationInfo)), ""))
	require.Equal(t, int64(2), page.Total)
	require.Len(t, items, 2)

	response := serve(t, server, http.MethodGet, "/api/notifications/"+strconv.FormatUint(first.ID, 10), "", "")
	require.Equal(t, http.StatusOK, response.Status)
	var one map[string]any
	require.NoError(t, json.Unmarshal(response.Body, &one))
	require.Equal(t, "first", one["title"])
	require.Equal(t, first.URL, one["url"])

	response = serve(t, server, http.MethodDelete, "/api/notifications/"+strconv.FormatUint(first.ID, 10), "", "")
	require.Equal(t, http.StatusNoContent, response.Status)
	require.Empty(t, response.Body)

	response = serve(t, server, http.MethodGet, "/api/notifications/"+strconv.FormatUint(first.ID, 10), "", "")
	require.Equal(t, http.StatusNotFound, response.Status)
	require.JSONEq(t, `{"code":404,"message":"record not found"}`, string(response.Body))

	response = serve(t, server, http.MethodDelete, "/api/notifications", "", "")
	require.Equal(t, http.StatusOK, response.Status)
	require.JSONEq(t, `{"message":"ok"}`, string(response.Body))

	items, page = decodeList(t, serve(t, server, http.MethodGet, "/api/notifications", "", ""))
	require.Empty(t, items)
	require.Equal(t, int64(0), page.Total)
}

func TestChannelCreateReadUpdateDelete(t *testing.T) {
	server, _ := newTestServer(t)

	response := serve(t, server, http.MethodPost, "/api/external_notifies", "",
		`{"type":"email","language":"en","config":{"smtp_password":"first"},"enabled":true}`)
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	var created map[string]any
	require.NoError(t, json.Unmarshal(response.Body, &created))
	id := uint64(created["id"].(float64))
	require.NotZero(t, id)
	require.Equal(t, "email", created["type"])
	require.EqualValues(t, 1, created["version"])
	require.Nil(t, created["config"], "a create response carries no stored configuration")

	stored, err := notifystore.GetChannel(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "first", stored.Config["smtp_password"])

	items, page := decodeList(t, serve(t, server, http.MethodGet, "/api/external_notifies", "", ""))
	require.Equal(t, int64(1), page.Total)
	require.Len(t, items, 1)
	require.Equal(t, map[string]any{"smtp_password": "first"}, items[0]["config"])

	// A read-only service token keeps the keys but loses every value.
	response = server.Serve(context.Background(), moduleapi.Params{
		Method: http.MethodGet, Path: "/api/external_notifies", ReadOnlyToken: true,
	})
	items, _ = decodeList(t, response)
	require.Equal(t, map[string]any{"smtp_password": moduleapi.RedactedValue}, items[0]["config"])

	response = serve(t, server, http.MethodGet, "/api/external_notifies/"+strconv.FormatUint(id, 10), "", "")
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	var detail map[string]any
	require.NoError(t, json.Unmarshal(response.Body, &detail))
	require.Equal(t, "first", detail["config"].(map[string]any)["smtp_password"])

	// PUT is what the frontend useCurdApi uses; POST and PATCH keep the old
	// verbs working.
	for index, method := range []string{http.MethodPut, http.MethodPost, http.MethodPatch} {
		response = serve(t, server, method, "/api/external_notifies/"+strconv.FormatUint(id, 10), "",
			`{"description":"updated","config":{"smtp_password":"second"},"enabled":false}`)
		require.Equal(t, http.StatusOK, response.Status, string(response.Body))
		var updated map[string]any
		require.NoError(t, json.Unmarshal(response.Body, &updated))
		require.Equal(t, "updated", updated["description"])
		require.EqualValues(t, 2+index, updated["version"])
	}

	stored, err = notifystore.GetChannel(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "updated", stored.Description)
	require.False(t, stored.Enabled)
	require.Equal(t, "second", stored.Config["smtp_password"])

	// An update without config keeps the stored configuration.
	response = serve(t, server, http.MethodPut, "/api/external_notifies/"+strconv.FormatUint(id, 10), "",
		`{"enabled":true}`)
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	stored, err = notifystore.GetChannel(context.Background(), id)
	require.NoError(t, err)
	require.True(t, stored.Enabled)
	require.Equal(t, "second", stored.Config["smtp_password"])

	response = serve(t, server, http.MethodDelete, "/api/external_notifies/"+strconv.FormatUint(id, 10), "", "")
	require.Equal(t, http.StatusNoContent, response.Status)
	require.Empty(t, response.Body)

	response = serve(t, server, http.MethodGet, "/api/external_notifies/"+strconv.FormatUint(id, 10), "", "")
	require.Equal(t, http.StatusNotFound, response.Status)

	// Filters reach the provider.
	items, _ = decodeList(t, serve(t, server, http.MethodGet, "/api/external_notifies", "enabled=true", ""))
	require.Empty(t, items)
}

func TestChannelValidationErrorsMatchCosyShape(t *testing.T) {
	server, _ := newTestServer(t)

	response := serve(t, server, http.MethodPost, "/api/external_notifies", "", `{"language":"en","config":{}}`)
	require.Equal(t, http.StatusNotAcceptable, response.Status)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(response.Body, &payload))
	require.Equal(t, "validate", payload["scope"])
	require.EqualValues(t, http.StatusNotAcceptable, payload["code"])
	require.Contains(t, payload["errors"], "type")

	response = serve(t, server, http.MethodPost, "/api/external_notifies", "", `{`)
	require.Equal(t, http.StatusNotAcceptable, response.Status)
	require.NoError(t, json.Unmarshal(response.Body, &payload))
	require.Equal(t, "validate", payload["scope"])
	require.Contains(t, payload["errors"], "body")
}

func TestUnknownRouteAnswersNotFound(t *testing.T) {
	server, _ := newTestServer(t)
	response := serve(t, server, http.MethodGet, "/api/external_notifies/test", "", "")
	require.Equal(t, http.StatusNotFound, response.Status)
	response = serve(t, server, http.MethodPost, "/api/external_notifies/test", "", `{}`)
	require.Equal(t, http.StatusNotFound, response.Status)
}

func TestSecretsRequireTheSecretsGrant(t *testing.T) {
	_, broker := newTestServer(t)
	_, err := notifystore.PutChannel(context.Background(), &model.ExternalNotify{
		Type: "telegram", Language: "en", Config: map[string]string{"bot_token": "stored"}, Enabled: true,
	})
	require.NoError(t, err)

	// A consumer without the secrets grant receives the data payload only.
	client, err := broker.Client("notify-without-secrets",
		[]storageapi.Collection{notifystore.ChannelCollection})
	require.NoError(t, err)
	page, err := client.List(context.Background(), storageapi.Query{Collection: notifystore.ChannelCollection})
	require.NoError(t, err)
	require.NotEmpty(t, page.Records)
	for _, record := range page.Records {
		require.Empty(t, record.Secrets, "a caller without the secrets grant receives no configuration")
	}
}
