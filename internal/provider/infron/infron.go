// Package infron configures the OpenAI adapter for Infron.
package infron

import (
	"net/http"

	"github.com/raven-clown/transponder/internal/provider/openai"
)

// DefaultBaseURL is Infron's API root, from https://infron.ai/docs/overview/quickstart/text.
const DefaultBaseURL = "https://llm.onerouter.pro/v1"

// New returns an Infron adapter. An empty baseURL selects DefaultBaseURL.
// An empty apiKey omits the Authorization header.
func New(name, baseURL, apiKey string, client *http.Client) *openai.Adapter {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return openai.New(openai.Options{Name: name, BaseURL: baseURL, APIKey: apiKey, Client: client})
}
