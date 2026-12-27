// Package trustedrouter configures the OpenAI adapter for TrustedRouter.
package trustedrouter

import (
	"net/http"

	"github.com/raven-clown/transponder/internal/provider/openai"
)

// DefaultBaseURL is TrustedRouter's OpenAI-compatible API, from
// https://trustedrouter.com/docs?utm_source=transponder.
const DefaultBaseURL = "https://api.trustedrouter.com/v1"

// New returns an adapter for TrustedRouter. An empty baseURL means DefaultBaseURL,
// and an empty apiKey sends no Authorization header.
func New(name, baseURL, apiKey string, client *http.Client) *openai.Adapter {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return openai.New(openai.Options{Name: name, BaseURL: baseURL, APIKey: apiKey, Client: client})
}
