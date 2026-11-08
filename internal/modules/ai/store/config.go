package aistore

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/llm"
	"github.com/0xJacky/Nginx-UI/internal/storageapi"
	"github.com/0xJacky/Nginx-UI/model"
	"github.com/0xJacky/Nginx-UI/settings"
	"gorm.io/gorm"
)

// ChatModelEntry is one model offered in the assistant, as the artifact reads
// it from the configuration record.
type ChatModelEntry struct {
	ID             uint64                    `json:"id"`
	Name           string                    `json:"name"`
	SortOrder      int                       `json:"sort_order"`
	ThinkingPreset string                    `json:"thinking_preset"`
	ThinkingParams map[string]map[string]any `json:"thinking_params"`
	CreatedAt      time.Time                 `json:"created_at"`
	UpdatedAt      time.Time                 `json:"updated_at"`
}

// ConfigData is the non-secret part of the AI configuration. The API token is
// kept in Secrets and only leaves the provider for a caller with the secrets
// grant.
type ConfigData struct {
	Provider             string           `json:"provider"`
	BaseURL              string           `json:"base_url"`
	Proxy                string           `json:"proxy"`
	Model                string           `json:"model"`
	APIType              string           `json:"api_type"`
	EnableCodeCompletion bool             `json:"enable_code_completion"`
	CodeCompletionModel  string           `json:"code_completion_model"`
	ChatModels           []ChatModelEntry `json:"chat_models"`
}

// ConfigSecrets is the secret part of the AI configuration.
type ConfigSecrets struct {
	Token string `json:"token"`
}

func (p *Provider) serveConfig(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	switch req.Op {
	case storageapi.OpGet:
		return p.getConfig(caller)
	case storageapi.OpList:
		return p.listConfigs(caller)
	case storageapi.OpCount:
		return storageapi.Response{Count: 1}, nil
	case storageapi.OpPut:
		return p.putConfig(caller, req)
	default:
		return fail(storageapi.CodeUnsupported, "operation "+req.Op+" is not supported"), nil
	}
}

func (p *Provider) getConfig(caller storageapi.Caller) (storageapi.Response, error) {
	record, err := p.configRecord(caller)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &record}, nil
}

func (p *Provider) listConfigs(caller storageapi.Caller) (storageapi.Response, error) {
	record, err := p.configRecord(caller)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Records: []storageapi.Record{record}}, nil
}

func (p *Provider) configRecord(caller storageapi.Caller) (storageapi.Record, error) {
	chatModels, err := p.chatModels()
	if err != nil {
		return storageapi.Record{}, err
	}
	saved := settings.OpenAISettings
	data, err := encodeJSON(ConfigData{
		Provider: saved.Provider, BaseURL: saved.BaseUrl, Proxy: saved.Proxy,
		Model: saved.Model, APIType: saved.APIType,
		EnableCodeCompletion: saved.EnableCodeCompletion,
		CodeCompletionModel:  saved.CodeCompletionModel,
		ChatModels:           chatModels,
	})
	if err != nil {
		return storageapi.Record{}, err
	}
	record := storageapi.Record{
		ID: ConfigRecordID, Collection: ConfigCollection, Version: 1, Data: data,
	}
	if caller.Secrets && saved.Token != "" {
		secrets, err := encodeJSON(ConfigSecrets{Token: saved.Token})
		if err != nil {
			return storageapi.Record{}, err
		}
		record.Secrets = secrets
	}
	return record, nil
}

func (p *Provider) chatModels() ([]ChatModelEntry, error) {
	var rows []model.LLMModel
	if err := p.db.Order("sort_order").Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	models := make([]ChatModelEntry, 0, len(rows))
	for _, row := range rows {
		models = append(models, ChatModelEntry{
			ID: row.ID, Name: row.Name, SortOrder: row.SortOrder,
			ThinkingPreset: row.ThinkingPreset, ThinkingParams: row.ThinkingParams,
			CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		})
	}
	// With no saved list the default model is offered on its own, exactly as
	// llm.ChatModels does, so an older configuration keeps working.
	if len(models) == 0 && settings.OpenAISettings.Model != "" {
		models = append(models, ChatModelEntry{
			Name: settings.OpenAISettings.Model, ThinkingPreset: "none",
		})
	}
	return models, nil
}

func (p *Provider) putConfig(caller storageapi.Caller, req storageapi.Request) (storageapi.Response, error) {
	if len(req.Mutations) != 1 || req.Mutations[0].Record == nil {
		return fail(storageapi.CodeUnsupported, "put requires one record"), nil
	}
	mutation := req.Mutations[0]
	var data ConfigData
	if err := json.Unmarshal(mutation.Record.Data, &data); err != nil {
		return fail(storageapi.CodeUnsupported, "invalid configuration record"), nil
	}
	models, err := validateChatModels(data.ChatModels)
	if err != nil {
		return fail(storageapi.CodeUnsupported, err.Error()), nil
	}

	saved := settings.OpenAISettings
	token := saved.Token
	if len(mutation.Record.Secrets) > 0 {
		var secrets ConfigSecrets
		if err := json.Unmarshal(mutation.Record.Secrets, &secrets); err != nil {
			return fail(storageapi.CodeUnsupported, "invalid configuration secrets"), nil
		}
		if secrets.Token != "" && secrets.Token != settings.RedactedSensitiveValue {
			token = secrets.Token
		}
	}

	if err := p.saveChatModels(models); err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	if err := settings.Update(func() {
		saved.Provider = data.Provider
		saved.BaseUrl = data.BaseURL
		saved.Proxy = data.Proxy
		saved.Model = data.Model
		saved.APIType = data.APIType
		saved.EnableCodeCompletion = data.EnableCodeCompletion
		saved.CodeCompletionModel = data.CodeCompletionModel
		saved.Token = token
	}); err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	record, err := p.configRecord(caller)
	if err != nil {
		return fail(storageapi.CodeUnavailable, err.Error()), nil
	}
	return storageapi.Response{Record: &record}, nil
}

// validateChatModels applies the rules llm.SaveChatModels enforces, so a
// malformed configuration is rejected with a stable message before any write.
func validateChatModels(entries []ChatModelEntry) ([]model.LLMModel, error) {
	models := make([]model.LLMModel, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			return nil, errChatModelName
		}
		if _, ok := seen[name]; ok {
			return nil, errDuplicateChatModel
		}
		seen[name] = struct{}{}
		preset := entry.ThinkingPreset
		if preset == "" {
			preset = "none"
		}
		if !slices.Contains(llm.ThinkingPresets, preset) {
			return nil, errUnknownThinkingPreset
		}
		for level := range entry.ThinkingParams {
			if !slices.Contains(llm.ThinkingLevels, level) {
				return nil, errUnknownThinkingLevel
			}
		}
		models = append(models, model.LLMModel{
			Name: name, ThinkingPreset: preset, ThinkingParams: entry.ThinkingParams,
			SortOrder: len(models),
		})
	}
	return models, nil
}

// saveChatModels replaces the offered models through the provider's own
// database handle, so the write is visible to the injected test database and
// not only to the process-wide one.
func (p *Provider) saveChatModels(models []model.LLMModel) error {
	return p.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.LLMModel{}).Error; err != nil {
			return err
		}
		if len(models) == 0 {
			return nil
		}
		return tx.Create(&models).Error
	})
}

type configError string

func (e configError) Error() string { return string(e) }

const (
	errChatModelName         = configError("model name is required")
	errDuplicateChatModel    = configError("a model is listed more than once")
	errUnknownThinkingPreset = configError("unknown thinking preset")
	errUnknownThinkingLevel  = configError("unknown thinking level")
)
