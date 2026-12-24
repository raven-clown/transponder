// Package hopscotch configures the OpenAI adapter for Hopscotch.
package hopscotch

import (
	"net/http"

	"github.com/raven-clown/transponder/internal/provider/openai"
)

// DefaultBaseURL is Hopscotch's OpenAI-compatible API, from
// https://docs.hopscotchlabs.ai/integrations/overview.
const DefaultBaseURL = "https://api.hopscotchlabs.ai/v1"

// New returns an adapter for Hopscotch. An empty baseURL means DefaultBaseURL,
// and an empty apiKey sends no Authorization header.
func New(name, baseURL, apiKey string, client *http.Client) *openai.Adapter {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return openai.New(openai.Options{Name: name, BaseURL: baseURL, APIKey: apiKey, Client: client})
}
