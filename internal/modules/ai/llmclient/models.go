package llmclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sashabaranov/go-openai"
)

// Model kinds let the settings page list chat models first and fold the rest
// away.
const (
	ModelKindChat       = "chat"
	ModelKindEmbedding  = "embedding"
	ModelKindAudio      = "audio"
	ModelKindImage      = "image"
	ModelKindModeration = "moderation"

	modelListTimeout = 10 * time.Second
)

// Model is one entry of a provider's model list.
type Model struct {
	ID      string `json:"id"`
	OwnedBy string `json:"owned_by"`
	Kind    string `json:"kind"`
}

var modelKindKeywords = []struct {
	kind     string
	keywords []string
}{
	{ModelKindModeration, []string{"moderation"}},
	{ModelKindEmbedding, []string{"embed", "rerank", "bge-", "bge:"}},
	{ModelKindAudio, []string{"whisper", "tts", "transcribe", "speech"}},
	{ModelKindImage, []string{"dall-e", "image", "stable-diffusion", "sdxl", "flux"}},
}

// ModelKind guesses what a model is used for from its id.
func ModelKind(id string) string {
	lowered := strings.ToLower(id)
	for _, candidate := range modelKindKeywords {
		for _, keyword := range candidate.keywords {
			if strings.Contains(lowered, keyword) {
				return candidate.kind
			}
		}
	}
	return ModelKindChat
}

// ListModels asks the provider described by cfg for its models.
func ListModels(ctx context.Context, cfg Config) ([]Model, error) {
	if openai.APIType(cfg.APIType) == openai.APITypeAzure {
		return nil, ErrModelListUnsupported
	}
	client, err := NewClient(cfg)
	if err != nil {
		return nil, ModelListUnreachable(err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, modelListTimeout)
	defer cancel()

	list, err := client.ListModels(ctx)
	if err != nil {
		return nil, classifyModelListError(err)
	}

	models := make([]Model, 0, len(list.Models))
	seen := make(map[string]struct{}, len(list.Models))
	for _, model := range list.Models {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, Model{ID: id, OwnedBy: model.OwnedBy, Kind: ModelKind(id)})
	}
	slices.SortFunc(models, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	return models, nil
}

func classifyModelListError(err error) error {
	var apiErr *openai.APIError
	if errors.As(err, &apiErr) {
		return modelListStatusError(apiErr.HTTPStatusCode, apiErr.Message)
	}
	var requestErr *openai.RequestError
	if errors.As(err, &requestErr) {
		return modelListStatusError(requestErr.HTTPStatusCode, requestErr.HTTPStatus)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrModelListTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrModelListTimeout
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
		return ErrModelListUnsupported
	}
	return ModelListUnreachable(err.Error())
}

func modelListStatusError(status int, message string) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrModelListUnauthorized
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return ErrModelListUnsupported
	}
	if message == "" {
		message = fmt.Sprintf("HTTP %d", status)
	}
	return ModelListUpstream(message)
}
