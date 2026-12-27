package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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
		{typ: "xai"},
		{typ: "vercel"},
		{typ: "siliconflow"},
		{typ: "cerebras"},
		{typ: "fireworks"},
		{typ: "hopscotch"},
		{typ: "trustedrouter"},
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

// TestBuildTypeHeaders checks the title a type sends of its own, that a configured one
// replaces it, and that other types send none.
func TestBuildTypeHeaders(t *testing.T) {
	tests := []struct {
		name    string
		typ     string
		headers map[string]string
		want    []string
	}{
		{"trustedrouter sends its title", "trustedrouter", nil, []string{"transponder"}},
		{"a configured title wins", "trustedrouter", map[string]string{"x-title": "my app"}, []string{"my app"}},
		{"openrouter sends no title", "openrouter", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := make(chan []string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got <- r.Header.Values("X-Title")
			}))
			defer srv.Close()
			s, ok := Lookup(tt.typ)
			if !ok {
				t.Fatal("not registered")
			}
			p := s.Build(Settings{Name: "p", BaseURL: srv.URL, APIKey: "k", Client: srv.Client(), Headers: tt.headers})
			n, ok := p.(provider.Native)
			if !ok {
				t.Fatalf("provider %T", p)
			}
			resp, err := n.Native(context.Background(),
				&provider.NativeCall{Path: "/chat/completions", Body: []byte(`{}`), Header: http.Header{}})
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if title := <-got; !slices.Equal(title, tt.want) {
				t.Fatalf("X-Title %v, want %v", title, tt.want)
			}
		})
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
