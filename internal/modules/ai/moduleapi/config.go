package moduleapi

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/modules/ai/llmclient"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
)

// configChatModel is one model entry of the ai/config record.
type configChatModel struct {
	ID             uint64                    `json:"id"`
	Name           string                    `json:"name"`
	SortOrder      int                       `json:"sort_order"`
	ThinkingPreset string                    `json:"thinking_preset"`
	ThinkingParams map[string]map[string]any `json:"thinking_params"`
	CreatedAt      time.Time                 `json:"created_at"`
	UpdatedAt      time.Time                 `json:"updated_at"`
}

// configData is the non-secret part of the ai/config record.
type configData struct {
	Provider             string            `json:"provider"`
	BaseURL              string            `json:"base_url"`
	Proxy                string            `json:"proxy"`
	Model                string            `json:"model"`
	APIType              string            `json:"api_type"`
	EnableCodeCompletion bool              `json:"enable_code_completion"`
	CodeCompletionModel  string            `json:"code_completion_model"`
	ChatModels           []configChatModel `json:"chat_models"`
}

type configSecrets struct {
	Token string `json:"token"`
}

func defaultConfigData() configData {
	return configData{
		Provider:   llmclient.ProviderOpenAI,
		APIType:    "OPEN_AI",
		ChatModels: []configChatModel{},
	}
}

// readConfig loads the configuration record and its secrets. A missing record
// answers the builtin defaults instead of failing the endpoint.
func (s *Server) readConfig(ctx context.Context) (configData, configSecrets, storageapi.Record, error) {
	record, err := s.store.Get(ctx, ConfigCollection, ConfigRecordID)
	if err != nil {
		var storageErr *storageapi.Error
		if errors.As(err, &storageErr) && storageErr.Code == storageapi.CodeNotFound {
			return defaultConfigData(), configSecrets{}, storageapi.Record{
				ID: ConfigRecordID, Collection: ConfigCollection, Version: 1,
			}, nil
		}
		return configData{}, configSecrets{}, storageapi.Record{}, err
	}
	data := defaultConfigData()
	if len(record.Data) > 0 {
		if err := json.Unmarshal(record.Data, &data); err != nil {
			return configData{}, configSecrets{}, storageapi.Record{}, err
		}
	}
	if data.ChatModels == nil {
		data.ChatModels = []configChatModel{}
	}
	var secrets configSecrets
	if len(record.Secrets) > 0 {
		if err := json.Unmarshal(record.Secrets, &secrets); err != nil {
			return configData{}, configSecrets{}, storageapi.Record{}, err
		}
	}
	return data, secrets, record, nil
}

// llmConfig converts the record to the artifact-side LLM client config.
func llmConfig(data configData, secrets configSecrets) llmclient.Config {
	models := make([]llmclient.ChatModel, 0, len(data.ChatModels))
	for _, model := range data.ChatModels {
		models = append(models, llmclient.ChatModel{
			Name: model.Name, ThinkingPreset: model.ThinkingPreset,
			ThinkingParams: model.ThinkingParams, SortOrder: model.SortOrder,
		})
	}
	return llmclient.Config{
		Provider: data.Provider, BaseURL: data.BaseURL, Proxy: data.Proxy,
		Token: secrets.Token, APIType: data.APIType, Model: data.Model,
		EnableCodeCompletion: data.EnableCodeCompletion,
		CodeCompletionModel:  data.CodeCompletionModel,
		ChatModels:           models,
	}
}

// chatModels is the GET /api/llm/chat_models response.
func (s *Server) chatModels(ctx context.Context) Response {
	data, _, _, err := s.readConfig(ctx)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{
		"default_model": data.Model,
		"models":        data.ChatModels,
	})
}

type chatModelPayload struct {
	Name           string                    `json:"name"`
	ThinkingPreset string                    `json:"thinking_preset"`
	ThinkingParams map[string]map[string]any `json:"thinking_params"`
}

type saveChatModelsPayload struct {
	Models []chatModelPayload `json:"models"`
}

// saveChatModels replaces the models offered in the assistant. The validation
// errors keep the cosy scope and numeric codes the builtin returned.
func (s *Server) saveChatModels(ctx context.Context, body string) Response {
	var payload saveChatModelsPayload
	if response := bindJSON(body, &payload); response != nil {
		return *response
	}
	models := make([]configChatModel, 0, len(payload.Models))
	seen := make(map[string]struct{}, len(payload.Models))
	for _, entry := range payload.Models {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			return validationError("Models", "Name is a required field")
		}
		if _, ok := seen[name]; ok {
			return modulekit.JSONResponse(http.StatusBadRequest, llmclient.ErrDuplicateChatModel)
		}
		seen[name] = struct{}{}
		preset := entry.ThinkingPreset
		if preset == "" {
			preset = "none"
		}
		if !slices.Contains(llmclient.ThinkingPresets, preset) {
			return modulekit.JSONResponse(http.StatusBadRequest, &llmclient.Error{
				Scope: "llm", Code: 40204, Message: "Unknown thinking preset: {0}", Params: []string{preset},
			})
		}
		for level := range entry.ThinkingParams {
			if !slices.Contains(llmclient.ThinkingLevels, level) {
				return modulekit.JSONResponse(http.StatusBadRequest, &llmclient.Error{
					Scope: "llm", Code: 40205, Message: "Unknown thinking level: {0}", Params: []string{level},
				})
			}
		}
		models = append(models, configChatModel{
			Name: name, SortOrder: len(models), ThinkingPreset: preset,
			ThinkingParams: entry.ThinkingParams,
		})
	}

	data, _, record, err := s.readConfig(ctx)
	if err != nil {
		return storageErrorResponse(err)
	}
	data.ChatModels = models
	updated, err := s.store.Put(ctx, storageapi.Record{
		ID: ConfigRecordID, Collection: ConfigCollection, Version: record.Version,
		Data: mustJSON(data),
	})
	if err != nil {
		return storageErrorResponse(err)
	}
	var stored configData
	if err := json.Unmarshal(updated.Data, &stored); err != nil {
		return storageErrorResponse(err)
	}
	if stored.ChatModels == nil {
		stored.ChatModels = []configChatModel{}
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{
		"default_model": stored.Model,
		"models":        stored.ChatModels,
	})
}
