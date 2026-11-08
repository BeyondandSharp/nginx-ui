package aistore_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	aistore "github.com/0xJacky/Nginx-UI/internal/modules/ai/store"
	"github.com/0xJacky/Nginx-UI/internal/storage"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/internal/testdb"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/sashabaranov/go-openai"
	"github.com/stretchr/testify/require"
	cSettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// setupStore returns a broker and a store client for the AI module identity.
func setupStore(t *testing.T) (*storage.Broker, storageapi.Store, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(testdb.DSN(t)), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.LLMSession{}, &model.LLMModel{}))
	broker := storage.NewBroker()
	require.NoError(t, aistore.Initialize(db, broker))
	client, err := broker.Client(aistore.Name, nil)
	require.NoError(t, err)
	return broker, client, db
}

// setupSettingsFile points the settings package at a fresh app.ini so the
// configuration provider can persist the values it writes.
func setupSettingsFile(t *testing.T) {
	t.Helper()
	previousConfPath := cSettings.ConfPath
	previous := *settings.OpenAISettings
	t.Cleanup(func() {
		cSettings.ConfPath = previousConfPath
		*settings.OpenAISettings = previous
	})
	confPath := filepath.Join(t.TempDir(), "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte("[app]\n[server]\nPort = 9000\n"), 0o644))
	settings.Init(confPath)
	cSettings.ConfPath = confPath
}

func createSession(t *testing.T, client storageapi.Store, data aistore.SessionData) storageapi.Record {
	t.Helper()
	raw, err := json.Marshal(data)
	require.NoError(t, err)
	record, err := client.Put(context.Background(), storageapi.Record{
		Collection: aistore.SessionsCollection, Data: raw,
	})
	require.NoError(t, err)
	return record
}

func TestSessionProviderRoundTrip(t *testing.T) {
	_, client, db := setupStore(t)
	ctx := context.Background()

	messages := []openai.ChatCompletionMessage{{Role: openai.ChatMessageRoleUser, Content: "hi"}}
	created := createSession(t, client, aistore.SessionData{
		Title: "First", Path: "/etc/nginx/nginx.conf",
		Messages: messages, MessageCount: len(messages), IsActive: true,
	})
	require.NotEmpty(t, created.ID)
	require.NotZero(t, created.Version)

	var stored model.LLMSession
	require.NoError(t, db.Where("session_id = ?", created.ID).First(&stored).Error)
	require.Equal(t, "First", stored.Title)

	got, err := client.Get(ctx, aistore.SessionsCollection, created.ID)
	require.NoError(t, err)
	var data aistore.SessionData
	require.NoError(t, json.Unmarshal(got.Data, &data))
	require.Equal(t, created.ID, data.SessionID)
	require.Equal(t, "First", data.Title)
	require.Equal(t, len(messages), data.MessageCount)
	require.True(t, data.IsActive)

	updated, err := client.Put(ctx, storageapi.Record{
		ID: created.ID, Collection: aistore.SessionsCollection, Version: created.Version,
		Data: mustJSON(t, aistore.SessionData{
			Title: "Renamed", Path: data.Path, Messages: messages,
			MessageCount: len(messages), IsActive: false,
		}),
	})
	require.NoError(t, err)
	require.Greater(t, updated.Version, created.Version)

	// A stale version is rejected with a conflict, as the contract requires.
	_, err = client.Put(ctx, storageapi.Record{
		ID: created.ID, Collection: aistore.SessionsCollection, Version: created.Version,
		Data: updated.Data,
	})
	requireStorageCode(t, err, storageapi.CodeConflict)

	require.NoError(t, client.Delete(ctx, aistore.SessionsCollection, created.ID, nil))
	_, err = client.Get(ctx, aistore.SessionsCollection, created.ID)
	requireStorageCode(t, err, storageapi.CodeNotFound)
}

func TestSessionProviderFiltersAndPagination(t *testing.T) {
	_, client, _ := setupStore(t)
	ctx := context.Background()

	terminal := createSession(t, client, aistore.SessionData{
		Title: "Terminal", Path: aistore.TerminalAssistantPath, IsActive: true,
	})
	file := createSession(t, client, aistore.SessionData{
		Title: "File", Path: "/etc/nginx/sites-enabled/default", IsActive: true,
	})
	createSession(t, client, aistore.SessionData{Title: "Empty path"})

	terminalPage, err := client.List(ctx, storageapi.Query{
		Collection: aistore.SessionsCollection,
		Where:      mustJSON(t, aistore.SessionFilter{Type: "terminal"}),
	})
	require.NoError(t, err)
	require.Len(t, terminalPage.Records, 1)
	require.Equal(t, terminal.ID, terminalPage.Records[0].ID)

	nginxPage, err := client.List(ctx, storageapi.Query{
		Collection: aistore.SessionsCollection,
		Where:      mustJSON(t, aistore.SessionFilter{Type: "nginx"}),
	})
	require.NoError(t, err)
	require.Len(t, nginxPage.Records, 2)

	pathPage, err := client.List(ctx, storageapi.Query{
		Collection: aistore.SessionsCollection,
		Where:      mustJSON(t, aistore.SessionFilter{Path: "/etc/nginx/sites-enabled/default"}),
	})
	require.NoError(t, err)
	require.Len(t, pathPage.Records, 1)
	require.Equal(t, file.ID, pathPage.Records[0].ID)

	total, err := client.Count(ctx, storageapi.Query{Collection: aistore.SessionsCollection})
	require.NoError(t, err)
	require.EqualValues(t, 3, total)

	// The cursor walk returns every session exactly once, newest first.
	seen := map[string]bool{}
	cursor := ""
	for i := 0; i < 5; i++ {
		page, err := client.List(ctx, storageapi.Query{
			Collection: aistore.SessionsCollection, Limit: 2, Cursor: cursor,
		})
		require.NoError(t, err)
		for _, record := range page.Records {
			require.False(t, seen[record.ID], "session %s was returned twice", record.ID)
			seen[record.ID] = true
		}
		cursor = page.Next
		if cursor == "" {
			break
		}
	}
	require.Len(t, seen, 3)
}

func TestConfigProviderSecrets(t *testing.T) {
	broker, client, _ := setupStore(t)
	previous := *settings.OpenAISettings
	t.Cleanup(func() { *settings.OpenAISettings = previous })
	settings.OpenAISettings.Provider = settings.OpenAIProviderCustom
	settings.OpenAISettings.BaseUrl = "https://example.com/v1"
	settings.OpenAISettings.Model = "gpt-test"
	settings.OpenAISettings.Token = "secret-token"

	record, err := client.Get(context.Background(), aistore.ConfigCollection, aistore.ConfigRecordID)
	require.NoError(t, err)
	var data aistore.ConfigData
	require.NoError(t, json.Unmarshal(record.Data, &data))
	require.Equal(t, "gpt-test", data.Model)
	require.NotContains(t, string(record.Data), "secret-token")

	var secrets aistore.ConfigSecrets
	require.NoError(t, json.Unmarshal(record.Secrets, &secrets))
	require.Equal(t, "secret-token", secrets.Token)

	// A consumer without the secrets grant receives the record without the
	// token, even when it was granted the collection.
	withoutSecrets, err := broker.Client("ai-reader", []storageapi.Collection{aistore.ConfigCollection})
	require.NoError(t, err)
	redacted, err := withoutSecrets.Get(context.Background(), aistore.ConfigCollection, aistore.ConfigRecordID)
	require.NoError(t, err)
	require.Empty(t, redacted.Secrets)
	require.NotContains(t, string(redacted.Data), "secret-token")
}

func TestConfigProviderPut(t *testing.T) {
	setupSettingsFile(t)
	_, client, db := setupStore(t)
	ctx := context.Background()

	record, err := client.Put(ctx, storageapi.Record{
		ID: aistore.ConfigRecordID, Collection: aistore.ConfigCollection, Version: 1,
		Data: mustJSON(t, aistore.ConfigData{
			Provider: settings.OpenAIProviderCustom,
			BaseURL:  "https://example.com/v1",
			Model:    "gpt-new",
			APIType:  string(openai.APITypeOpenAI),
			ChatModels: []aistore.ChatModelEntry{
				{Name: "gpt-new", ThinkingPreset: "none"},
				{Name: "gpt-think", ThinkingPreset: "openai",
					ThinkingParams: map[string]map[string]any{"high": {"reasoning_effort": "high"}}},
			},
		}),
		Secrets: mustJSON(t, aistore.ConfigSecrets{Token: "new-token"}),
	})
	require.NoError(t, err)
	var updated aistore.ConfigData
	require.NoError(t, json.Unmarshal(record.Data, &updated))
	require.Len(t, updated.ChatModels, 2)
	require.Equal(t, "new-token", settings.OpenAISettings.Token)
	require.Equal(t, "gpt-new", settings.OpenAISettings.Model)
	require.Equal(t, "https://example.com/v1", settings.OpenAISettings.BaseUrl)

	var models []model.LLMModel
	require.NoError(t, db.Order("sort_order").Find(&models).Error)
	require.Len(t, models, 2)
	require.Equal(t, "gpt-think", models[1].Name)

	// The redacted placeholder keeps the stored token.
	_, err = client.Put(ctx, storageapi.Record{
		ID: aistore.ConfigRecordID, Collection: aistore.ConfigCollection, Version: 1,
		Data:    record.Data,
		Secrets: mustJSON(t, aistore.ConfigSecrets{Token: settings.RedactedSensitiveValue}),
	})
	require.NoError(t, err)
	require.Equal(t, "new-token", settings.OpenAISettings.Token)
}

func TestDisableUnregistersProvider(t *testing.T) {
	setupStore(t)
	require.True(t, aistore.Enabled())
	aistore.Disable()
	t.Cleanup(func() { aistore.Disable() })
	require.False(t, aistore.Enabled())
	_, err := aistore.Client()
	require.ErrorIs(t, err, aistore.ErrDisabled)
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}

func requireStorageCode(t *testing.T, err error, code string) {
	t.Helper()
	var storageErr *storageapi.Error
	require.ErrorAs(t, err, &storageErr)
	require.Equal(t, code, storageErr.Code)
}
