// Package martllm configures the OpenAI adapter for MartLLM.
package martllm

import (
	"net/http"

	"github.com/raven-clown/transponder/internal/provider/openai"
)

// DefaultBaseURL is MartLLM's OpenAI-compatible API, from
// https://martllm.com/docs.
const DefaultBaseURL = "https://api.martllm.com/v1"

// New returns an adapter for MartLLM. An empty baseURL means DefaultBaseURL,
// and an empty apiKey sends no Authorization header.
func New(name, baseURL, apiKey string, client *http.Client) *openai.Adapter {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return openai.New(openai.Options{Name: name, BaseURL: baseURL, APIKey: apiKey, Client: client})
}
