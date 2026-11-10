package moduleapi

import (
	"context"
	"github.com/0xJacky/Nginx-UI/internal/modulekit"
	"net/http"
	"net/url"
	"slices"

	"github.com/0xJacky/Nginx-UI/internal/modules/ai/llmclient"
	"github.com/sashabaranov/go-openai"
)

// listModelsPayload carries the values of the settings form, which may not be
// saved yet, so a user can check a connection before committing to it.
type listModelsPayload struct {
	Provider string `json:"provider"`
	BaseUrl  string `json:"base_url"`
	Token    string `json:"token"`
	Proxy    string `json:"proxy"`
	APIType  string `json:"api_type"`
}

// listModels lists the models of the provider described in the payload.
func (s *Server) listModels(ctx context.Context, body string) Response {
	var payload listModelsPayload
	if response := bindJSON(body, &payload); response != nil {
		return *response
	}
	if response := validateListModelsPayload(payload); response != nil {
		return *response
	}
	data, secrets, _, err := s.readConfig(ctx)
	if err != nil {
		return storageErrorResponse(err)
	}

	options := llmclient.Config{
		Provider: payload.Provider, BaseURL: payload.BaseUrl, Proxy: payload.Proxy,
		Token: payload.Token, APIType: payload.APIType,
	}
	if payload.Token == RedactedValue {
		token, tokenErr := storedTokenFor(options, llmConfig(data, secrets))
		if tokenErr != nil {
			return modulekit.JSONResponse(http.StatusBadRequest, tokenErr)
		}
		options.Token = token
	}

	models, err := llmclient.ListModels(ctx, options)
	if err != nil {
		return modulekit.JSONResponse(http.StatusBadRequest, err)
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{"models": models})
}

// storedTokenFor resolves the redacted token placeholder to the saved token.
// The saved token is only sent to the saved endpoint through the saved proxy:
// otherwise anyone who can open the settings page could point the base URL at
// a server of their own and read the token from the request.
func storedTokenFor(options llmclient.Config, saved llmclient.Config) (string, error) {
	if saved.Token == "" {
		return "", nil
	}
	if options.GetBaseURL() != saved.GetBaseURL() ||
		options.Proxy != saved.Proxy ||
		options.APIType != saved.APIType {
		return "", llmclient.ErrModelListTokenRequired
	}
	return saved.Token, nil
}

// codeCompletionEnabled reports the feature flag of the editor integration.
func (s *Server) codeCompletionEnabled(ctx context.Context) Response {
	data, _, _, err := s.readConfig(ctx)
	if err != nil {
		return storageErrorResponse(err)
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{"enabled": data.EnableCodeCompletion})
}

type generateTitlePayload struct {
	Messages []openai.ChatCompletionMessage `json:"messages"`
}

// generateTitle generates a session title from the messages with the saved
// model.
func (s *Server) generateTitle(ctx context.Context, body string) Response {
	var payload generateTitlePayload
	if response := bindJSON(body, &payload); response != nil {
		return *response
	}
	if payload.Messages == nil {
		return validationError("Messages", "Messages is a required field")
	}
	data, secrets, _, err := s.readConfig(ctx)
	if err != nil {
		return storageErrorResponse(err)
	}
	title, err := llmclient.GenerateSessionTitle(ctx, llmConfig(data, secrets), payload.Messages)
	if err != nil {
		return modulekit.ErrorResponse(http.StatusInternalServerError, err.Error())
	}
	return modulekit.JSONResponse(http.StatusOK, map[string]any{"title": title})
}

// validateListModelsPayload mirrors the binding rules of the builtin payload:
// an unknown provider or API type and a malformed URL are rejected before any
// request leaves the process.
func validateListModelsPayload(payload listModelsPayload) *Response {
	if payload.Provider != "" && !slices.Contains([]string{
		llmclient.ProviderOpenAI, llmclient.ProviderAtlasCloud,
		llmclient.ProviderMiniMax, llmclient.ProviderCustom,
	}, payload.Provider) {
		response := validationError("Provider", "Provider must be one of openai atlas_cloud minimax custom")
		return &response
	}
	if payload.APIType != "" && payload.APIType != "OPEN_AI" && payload.APIType != "AZURE" {
		response := validationError("APIType", "APIType must be one of OPEN_AI AZURE")
		return &response
	}
	for field, value := range map[string]string{"BaseUrl": payload.BaseUrl, "Proxy": payload.Proxy} {
		if value == "" {
			continue
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			response := validationError(field, field+" must be a valid URL")
			return &response
		}
	}
	return nil
}
