// Package greenpt configures the OpenAI adapter for GreenPT.
package greenpt

import (
	"net/http"

	"github.com/raven-clown/transponder/internal/provider/openai"
)

// DefaultBaseURL is GreenPT's EU endpoint, from https://docs.greenpt.ai/chat-completion.
const DefaultBaseURL = "https://api.greenpt.ai/v1"

// New returns a GreenPT adapter. An empty baseURL selects the EU endpoint.
func New(name, baseURL, apiKey string, client *http.Client) *openai.Adapter {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return openai.New(openai.Options{Name: name, BaseURL: baseURL, APIKey: apiKey, Client: client})
}
