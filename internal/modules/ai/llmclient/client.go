// Package llmclient is the artifact-side LLM client of the AI module. It
// imports the OpenAI SDK and the standard library only: the controller
// settings, the database and Gin stay in the core, so cmd/plugins/ai can link
// this package without pulling in the controller.
//
// The configuration is passed in by the caller, which reads it from the
// ai/config storage record. The behavior mirrors internal/llm, which remains
// the core implementation, so a migrated endpoint answers the same payloads to
// the same provider requests.
package llmclient

import (
	"crypto/tls"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sashabaranov/go-openai"
)

// Provider names the settings form accepts.
const (
	ProviderOpenAI     = "openai"
	ProviderAtlasCloud = "atlas_cloud"
	ProviderMiniMax    = "minimax"
	ProviderCustom     = "custom"

	AtlasCloudBaseURL      = "https://api.atlascloud.ai/v1"
	MiniMaxGlobalOpenAIURL = "https://api.minimax.io/v1"
	MiniMaxCNOpenAIURL     = "https://api.minimaxi.com/v1"
)

// Thinking levels a chat can ask for.
const (
	ThinkingOff    = "off"
	ThinkingLow    = "low"
	ThinkingMedium = "medium"
	ThinkingHigh   = "high"
)

// ThinkingLevels lists the accepted levels.
var ThinkingLevels = []string{ThinkingOff, ThinkingLow, ThinkingMedium, ThinkingHigh}

// ThinkingPresets lists the provider conventions the settings page can save.
var ThinkingPresets = []string{
	"none", "openai", "thinking_type", "qwen", "openrouter", "anthropic", "chat_template", "custom",
}

// ChatModel is one model offered in the assistant.
type ChatModel struct {
	Name           string                    `json:"name"`
	ThinkingPreset string                    `json:"thinking_preset"`
	ThinkingParams map[string]map[string]any `json:"thinking_params,omitempty"`
	SortOrder      int                       `json:"sort_order"`
}

// Config is the LLM provider configuration the artifact read from its
// ai/config record. The token is the plaintext value from the secrets part of
// the record; the storage gateway only returns it to a caller with the secrets
// grant.
type Config struct {
	Provider             string
	BaseURL              string
	Proxy                string
	Token                string
	APIType              string
	Model                string
	EnableCodeCompletion bool
	CodeCompletionModel  string
	ChatModels           []ChatModel
}

// NormalizeBaseURL trims whitespace and trailing slashes.
func NormalizeBaseURL(baseURL string) string {
	return strings.TrimRight(strings.TrimSpace(baseURL), "/")
}

// GetProvider resolves the provider name from the base URL, like the settings
// getter does.
func (c Config) GetProvider() string {
	switch NormalizeBaseURL(c.BaseURL) {
	case AtlasCloudBaseURL:
		return ProviderAtlasCloud
	case MiniMaxGlobalOpenAIURL, MiniMaxCNOpenAIURL:
		return ProviderMiniMax
	}
	if c.Provider == "" {
		return ProviderOpenAI
	}
	return c.Provider
}

// GetBaseURL returns the configured base URL, or the provider default.
func (c Config) GetBaseURL() string {
	if baseURL := NormalizeBaseURL(c.BaseURL); baseURL != "" {
		return baseURL
	}
	switch c.GetProvider() {
	case ProviderAtlasCloud:
		return AtlasCloudBaseURL
	case ProviderMiniMax:
		return MiniMaxGlobalOpenAIURL
	default:
		return ""
	}
}

// CodeCompletionModelName returns the model used for code completion.
func (c Config) CodeCompletionModelName() string {
	if c.CodeCompletionModel == "" {
		return c.Model
	}
	return c.CodeCompletionModel
}

// insecureSkipVerify reads the operator's TLS setting from the inherited
// environment, because the artifact cannot link the core settings package.
func insecureSkipVerify() bool {
	value, err := strconv.ParseBool(os.Getenv("NGINX_UI_HTTP_INSECURE_SKIP_VERIFY"))
	return err == nil && value
}

func newTransport() (*http.Transport, error) {
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: insecureSkipVerify()},
		IdleConnTimeout:     90 * time.Second,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 4,
	}
	return transport, nil
}

// NewClient builds an OpenAI client for cfg.
func NewClient(cfg Config) (*openai.Client, error) {
	var config openai.ClientConfig
	baseURL := cfg.GetBaseURL()
	if openai.APIType(cfg.APIType) == openai.APITypeAzure {
		config = openai.DefaultAzureConfig(cfg.Token, baseURL)
	} else {
		config = openai.DefaultConfig(cfg.Token)
	}

	if cfg.Proxy != "" {
		transport, err := newTransport()
		if err != nil {
			return nil, err
		}
		proxyURL, err := parseProxyURL(cfg.Proxy)
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(proxyURL)
		config.HTTPClient = &http.Client{Transport: transport}
	}

	if baseURL != "" {
		config.BaseURL = baseURL
	}

	config.HTTPClient = extraBodyDoer{next: config.HTTPClient}
	return openai.NewClientWithConfig(config), nil
}
