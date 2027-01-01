// Package registry lists every provider type transponder can build. Adding a provider is
// a package under internal/provider and one entry in specs below.
package registry

import (
	"net/http"
	"sort"

	"github.com/raven-clown/transponder/internal/provider"
	"github.com/raven-clown/transponder/internal/provider/anthropic"
	"github.com/raven-clown/transponder/internal/provider/cerebras"
	"github.com/raven-clown/transponder/internal/provider/cloudflare"
	"github.com/raven-clown/transponder/internal/provider/echo"
	"github.com/raven-clown/transponder/internal/provider/fireworks"
	"github.com/raven-clown/transponder/internal/provider/gemini"
	"github.com/raven-clown/transponder/internal/provider/github"
	"github.com/raven-clown/transponder/internal/provider/greenpt"
	"github.com/raven-clown/transponder/internal/provider/groq"
	"github.com/raven-clown/transponder/internal/provider/hopscotch"
	"github.com/raven-clown/transponder/internal/provider/infron"
	"github.com/raven-clown/transponder/internal/provider/litellm"
	"github.com/raven-clown/transponder/internal/provider/llamacpp"
	"github.com/raven-clown/transponder/internal/provider/lmstudio"
	"github.com/raven-clown/transponder/internal/provider/martllm"
	"github.com/raven-clown/transponder/internal/provider/mistral"
	"github.com/raven-clown/transponder/internal/provider/moonshot"
	"github.com/raven-clown/transponder/internal/provider/nvidia"
	"github.com/raven-clown/transponder/internal/provider/ollama"
	"github.com/raven-clown/transponder/internal/provider/openai"
	"github.com/raven-clown/transponder/internal/provider/openrouter"
	"github.com/raven-clown/transponder/internal/provider/siliconflow"
	"github.com/raven-clown/transponder/internal/provider/together"
	"github.com/raven-clown/transponder/internal/provider/trustedrouter"
	"github.com/raven-clown/transponder/internal/provider/vercel"
	"github.com/raven-clown/transponder/internal/provider/vllm"
	"github.com/raven-clown/transponder/internal/provider/xai"
)

// Settings are the values a provider is built from.
type Settings struct {
	Name    string
	BaseURL string
	APIKey  string
	Client  *http.Client
	// Headers are sent on every call, next to the adapter's own. They are checked with
	// provider.CheckHeaders when the config loads.
	Headers map[string]string
}

// Spec describes one provider type.
type Spec struct {
	Type         string
	NeedsBaseURL bool
	Free         bool
	New          func(Settings) provider.Provider
}

// Build makes a provider of this type from s, with s.Headers on its client.
func (sp Spec) Build(s Settings) provider.Provider {
	s.Client = provider.WithHeaders(s.Client, s.Headers)
	return sp.New(s)
}

var specs = []Spec{
	{Type: "echo", Free: true, New: func(s Settings) provider.Provider { return echo.New(s.Name) }},
	{Type: "openai", New: func(s Settings) provider.Provider {
		return openai.New(openai.Options{Name: s.Name, BaseURL: s.BaseURL, APIKey: s.APIKey, Client: s.Client, MaxCompletionTokens: true, OmitTopK: true})
	}},
	{Type: "ollama", Free: true, New: func(s Settings) provider.Provider {
		return ollama.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "litellm", New: func(s Settings) provider.Provider {
		return litellm.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "cloudflare", NeedsBaseURL: true, New: func(s Settings) provider.Provider {
		return cloudflare.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "anthropic", New: func(s Settings) provider.Provider {
		return anthropic.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "gemini", New: func(s Settings) provider.Provider {
		return gemini.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "github", New: func(s Settings) provider.Provider {
		return github.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "openrouter", New: func(s Settings) provider.Provider {
		return openrouter.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "infron", New: func(s Settings) provider.Provider {
		return infron.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "xai", New: func(s Settings) provider.Provider {
		return xai.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "vercel", New: func(s Settings) provider.Provider {
		return vercel.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "mistral", New: func(s Settings) provider.Provider {
		return mistral.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "nvidia", New: func(s Settings) provider.Provider {
		return nvidia.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "moonshot", New: func(s Settings) provider.Provider {
		return moonshot.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "greenpt", New: func(s Settings) provider.Provider {
		return greenpt.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "groq", New: func(s Settings) provider.Provider {
		return groq.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "together", New: func(s Settings) provider.Provider {
		return together.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "fireworks", New: func(s Settings) provider.Provider {
		return fireworks.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "hopscotch", New: func(s Settings) provider.Provider {
		return hopscotch.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "martllm", New: func(s Settings) provider.Provider {
		return martllm.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "trustedrouter", New: func(s Settings) provider.Provider {
		return trustedrouter.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "cerebras", New: func(s Settings) provider.Provider {
		return cerebras.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "siliconflow", New: func(s Settings) provider.Provider {
		return siliconflow.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "vllm", Free: true, New: func(s Settings) provider.Provider {
		return vllm.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "llamacpp", Free: true, New: func(s Settings) provider.Provider {
		return llamacpp.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
	{Type: "lmstudio", Free: true, New: func(s Settings) provider.Provider {
		return lmstudio.New(s.Name, s.BaseURL, s.APIKey, s.Client)
	}},
}

// Lookup returns the spec for a provider type.
func Lookup(typ string) (Spec, bool) {
	for _, s := range specs {
		if s.Type == typ {
			return s, true
		}
	}
	return Spec{}, false
}

// Types returns the registered provider types in order.
func Types() []string {
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Type
	}
	sort.Strings(out)
	return out
}
