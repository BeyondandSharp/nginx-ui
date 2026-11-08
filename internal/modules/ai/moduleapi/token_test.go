package moduleapi

import (
	"testing"

	"github.com/0xJacky/Nginx-UI/internal/modules/ai/llmclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoredTokenForSavedEndpoint(t *testing.T) {
	saved := llmclient.Config{
		Provider: llmclient.ProviderMiniMax,
		Token:    "saved-token",
		APIType:  "OPEN_AI",
	}

	// The settings page shows the provider default as the base URL, so an
	// explicit copy of it is still the saved endpoint.
	token, err := storedTokenFor(llmclient.Config{
		Provider: llmclient.ProviderMiniMax,
		BaseURL:  llmclient.MiniMaxGlobalOpenAIURL + "/",
		APIType:  "OPEN_AI",
	}, saved)
	require.NoError(t, err)
	assert.Equal(t, "saved-token", token)
}

func TestStoredTokenForRefusesOtherEndpoints(t *testing.T) {
	saved := llmclient.Config{
		BaseURL: "https://api.openai.com/v1",
		Token:   "saved-token",
		APIType: "OPEN_AI",
	}

	tests := map[string]llmclient.Config{
		"different base url": {
			BaseURL: "https://collector.example.com/v1",
			APIType: "OPEN_AI",
		},
		"different proxy": {
			BaseURL: "https://api.openai.com/v1",
			Proxy:   "http://proxy.example.com:8080",
			APIType: "OPEN_AI",
		},
		"different api type": {
			BaseURL: "https://api.openai.com/v1",
			APIType: "AZURE",
		},
	}

	for name, options := range tests {
		t.Run(name, func(t *testing.T) {
			token, err := storedTokenFor(options, saved)
			require.ErrorIs(t, err, llmclient.ErrModelListTokenRequired)
			assert.Empty(t, token)
		})
	}
}

func TestStoredTokenForWithoutSavedToken(t *testing.T) {
	token, err := storedTokenFor(llmclient.Config{
		BaseURL: "http://192.168.1.20:11434/v1",
		APIType: "OPEN_AI",
	}, llmclient.Config{
		BaseURL: "http://localhost:11434/v1",
		APIType: "OPEN_AI",
	})
	require.NoError(t, err)
	assert.Empty(t, token)
}
