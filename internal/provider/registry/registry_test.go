package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/raven-clown/transponder/internal/provider"
)

func TestLookup(t *testing.T) {
	tests := []struct {
		typ          string
		needsBaseURL bool
		free         bool
	}{
		{typ: "echo", free: true},
		{typ: "openai"},
		{typ: "ollama", free: true},
		{typ: "litellm"},
		{typ: "cloudflare", needsBaseURL: true},
		{typ: "github"},
		{typ: "openrouter"},
		{typ: "infron"},
		{typ: "xai"},
		{typ: "vercel"},
		{typ: "siliconflow"},
		{typ: "cerebras"},
		{typ: "fireworks"},
		{typ: "hopscotch"},
		{typ: "martllm"},
		{typ: "trustedrouter"},
		{typ: "greenpt"},
		{typ: "groq"},
		{typ: "nvidia"},
		{typ: "mistral"},
		{typ: "moonshot"},
		{typ: "anthropic"},
		{typ: "gemini"},
		{typ: "vllm", free: true},
		{typ: "llamacpp", free: true},
		{typ: "lmstudio", free: true},
	}
	for _, tt := range tests {
		t.Run(tt.typ, func(t *testing.T) {
			s, ok := Lookup(tt.typ)
			if !ok {
				t.Fatal("not registered")
			}
			if s.Type != tt.typ || s.NeedsBaseURL != tt.needsBaseURL || s.Free != tt.free {
				t.Fatalf("spec %+v", s)
			}
			p := s.New(Settings{Name: "n", BaseURL: "http://localhost:1/v1", APIKey: "k", Client: http.DefaultClient})
			if p == nil || p.Name() != "n" {
				t.Fatalf("provider %v", p)
			}
		})
	}
	if _, ok := Lookup("bedrock"); ok {
		t.Fatal("bedrock should not be registered")
	}
}

// TestBuildSendsHeaders is an authenticated Cloudflare AI Gateway: the gateway token goes in
// cf-aig-authorization next to the provider key.
func TestBuildSendsHeaders(t *testing.T) {
	got := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		_, _ = io.WriteString(w, `{}`)
	}))
	defer upstream.Close()

	spec, _ := Lookup("cloudflare")
	p := spec.Build(Settings{Name: "cf", BaseURL: upstream.URL + "/v1/acct/gw/compat", APIKey: "provider-key", Client: upstream.Client(),
		Headers: map[string]string{"cf-aig-authorization": "Bearer gateway-token"}})
	native, ok := p.(provider.Native)
	if !ok {
		t.Fatal("cloudflare is not a native provider")
	}
	resp, err := native.Native(context.Background(), &provider.NativeCall{Path: "/chat/completions", Body: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	h := <-got
	if h.Get("Cf-Aig-Authorization") != "Bearer gateway-token" || h.Get("Authorization") != "Bearer provider-key" {
		t.Fatalf("headers %v", h)
	}
}

func TestTypesSorted(t *testing.T) {
	types := Types()
	if len(types) < 5 || !sort.StringsAreSorted(types) {
		t.Fatalf("types %v", types)
	}
	for _, typ := range types {
		if _, ok := Lookup(typ); !ok {
			t.Fatalf("%s listed but not found", typ)
		}
	}
}
