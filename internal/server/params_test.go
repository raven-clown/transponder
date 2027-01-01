package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/limits"
	"github.com/raven-clown/transponder/internal/params"
	"github.com/raven-clown/transponder/internal/provider/registry"
	"github.com/raven-clown/transponder/internal/router"
)

const (
	oaAnswer = `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
	anAnswer = `{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`
	rsAnswer = `{"id":"r","object":"response","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
)

// capturing is an upstream that keeps the last body it was sent and answers with answer.
type capturing struct {
	mu   sync.Mutex
	body map[string]json.RawMessage
}

func capture(t *testing.T, answer string) (*capturing, *httptest.Server) {
	t.Helper()
	c := &capturing{}
	return c, upstream(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]json.RawMessage
		_ = json.Unmarshal(b, &m)
		c.mu.Lock()
		c.body = m
		c.mu.Unlock()
		_, _ = io.WriteString(w, answer)
	})
}

func (c *capturing) field(name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.body[name])
}

func withParams(t *testing.T, r router.Route, cfg params.Config) router.Route {
	t.Helper()
	p, err := params.Compile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.Params = p
	return r
}

func TestParamsEachEndpoint(t *testing.T) {
	cfg := params.Config{"max_tokens": {Default: 1024}}
	cases := []struct {
		name, path, body, answer, field string
		route                           func(string, string, *httptest.Server) router.Route
	}{
		{"chat", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, oaAnswer, "max_tokens", openaiRoute},
		{"responses", "/v1/responses", `{"model":"m","input":"hi"}`, rsAnswer, "max_output_tokens", openaiRoute},
		{"messages", "/v1/messages", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, anAnswer, "max_tokens", anthropicRoute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, srv := capture(t, tc.answer)
			e := setupRoutes(t, []router.Route{withParams(t, tc.route("*", "", srv), cfg)})
			headers := e.auth()
			headers["x-api-key"] = e.key
			res, err := e.doPath(http.MethodPost, tc.path, headers, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if res.status != http.StatusOK {
				t.Fatalf("status %d: %s", res.status, res.body)
			}
			if got := up.field(tc.field); got != "1024" {
				t.Fatalf("%s = %q upstream, want the default 1024", tc.field, got)
			}
		})
	}
}

var tokensLeft = regexp.MustCompile(`;r=(\d+);`)

func TestParamsBeforeLimits(t *testing.T) {
	const perMinute = 100_000
	cases := []struct {
		name        string
		profileCap  int64
		wantSent    string
		wantReserve int64
	}{
		{"profile cap lower", 512, "512", 512},
		{"route default lower", 2048, "1024", 1024},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, srv := capture(t, oaAnswer)
			route := withParams(t, openaiRoute("*", "", srv), params.Config{"max_tokens": {Default: 1024}})
			rate := limits.Rate{N: perMinute, Per: time.Minute}
			e := setupLimited(t, []router.Route{route}, oneProfile(func(p *limits.Profile) {
				p.MaxOutputTokens, p.TokenRate = tc.profileCap, &rate
			}))
			res := e.post(t, ping)
			if res.status != http.StatusOK {
				t.Fatalf("status %d: %s", res.status, res.body)
			}
			if got := up.field("max_tokens"); got != tc.wantSent {
				t.Errorf("max_tokens %q upstream, want %s", got, tc.wantSent)
			}
			m := tokensLeft.FindStringSubmatch(res.header.Get("RateLimit"))
			if m == nil {
				t.Fatalf("no token rate in %q", res.header.Get("RateLimit"))
			}
			left, _ := strconv.ParseInt(m[1], 10, 64)
			// What is left is the rate less the input estimate, a few tokens, and the reservation.
			if reserved := perMinute - left; reserved < tc.wantReserve || reserved > tc.wantReserve+50 {
				t.Errorf("reserved %d tokens, want %d and the input", reserved, tc.wantReserve)
			}
		})
	}
}

func TestParamsTranslated(t *testing.T) {
	up, srv := capture(t, oaAnswer)
	route := withParams(t, openaiRoute("*", "", srv), params.Config{"temperature": {Max: 1}})
	e := setupRoutes(t, []router.Route{route})
	res := e.messages(t, nil, `{"model":"m","max_tokens":10,"temperature":1.8,"messages":[{"role":"user","content":"hi"}]}`)
	if res.status != http.StatusOK {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	if got := up.field("temperature"); got != "1" {
		t.Fatalf("temperature %q upstream, want the bound 1", got)
	}
}

func TestTopKTranslated(t *testing.T) {
	const gmAnswer = `{"candidates":[{"content":{"parts":[{"text":"x"}]},"finishReason":"STOP"}]}`
	target := func(typ string, srv *httptest.Server) router.Route {
		spec, ok := registry.Lookup(typ)
		if !ok {
			t.Fatalf("no provider type %q", typ)
		}
		p := spec.New(registry.Settings{Name: typ, BaseURL: srv.URL, APIKey: "k", Client: srv.Client()})
		return router.Route{Match: "*", Targets: []router.Target{{Provider: p, Type: typ, Model: "up"}}}
	}
	const ask = `"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]`
	routeDefault := params.Config{"top_k": {Default: 40}}
	cases := []struct {
		name, typ, path, body, answer string
		cfg                           params.Config
		want                          string // top_k or generationConfig.topK upstream, empty when left out
	}{
		{"chat default to gemini", "gemini", "/v1/chat/completions", `{` + ask + `}`, gmAnswer, routeDefault, "40"},
		{"messages to gemini", "gemini", "/v1/messages", `{` + ask + `,"top_k":7}`, gmAnswer, nil, "7"},
		{"no limit to gemini", "gemini", "/v1/messages", `{` + ask + `,"top_k":-1}`, gmAnswer, nil, ""},
		{"messages to vllm", "vllm", "/v1/messages", `{` + ask + `,"top_k":7}`, oaAnswer, nil, "7"},
		{"no limit to vllm", "vllm", "/v1/messages", `{` + ask + `,"top_k":-1}`, oaAnswer, nil, "-1"},
		{"messages to openai", "openai", "/v1/messages", `{` + ask + `,"top_k":7}`, oaAnswer, nil, ""},
		{"chat default to anthropic", "anthropic", "/v1/chat/completions", `{` + ask + `}`, anAnswer, routeDefault, ""},
		{"messages default to anthropic", "anthropic", "/v1/messages", `{` + ask + `}`, anAnswer, routeDefault, "40"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, srv := capture(t, tc.answer)
			route := target(tc.typ, srv)
			if tc.cfg != nil {
				route = withParams(t, route, tc.cfg)
			}
			e := setupRoutes(t, []router.Route{route})
			headers := e.auth()
			headers["x-api-key"] = e.key
			res, err := e.doPath(http.MethodPost, tc.path, headers, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if res.status != http.StatusOK {
				t.Fatalf("status %d: %s", res.status, res.body)
			}
			got := up.field("top_k")
			if tc.typ == "gemini" {
				var cfg map[string]json.RawMessage
				if err := json.Unmarshal([]byte(up.field("generationConfig")), &cfg); err != nil {
					t.Fatal(err)
				}
				got = string(cfg["topK"])
			}
			if got != tc.want {
				t.Fatalf("top_k %q upstream, want %q", got, tc.want)
			}
		})
	}
}

func TestParamsKeepThinkingUnderMaxTokens(t *testing.T) {
	cases := []struct {
		name       string
		max        int
		wantMax    string
		wantBudget int // zero when thinking is dropped
	}{
		{"budget lowered to fit", 4096, "4096", 4095},
		// Anthropic refuses a budget under 1024, so thinking goes.
		{"thinking dropped", 1000, "1000", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up, srv := capture(t, anAnswer)
			route := withParams(t, anthropicRoute("*", "", srv), params.Config{"max_tokens": {Max: tc.max}})
			e := setupRoutes(t, []router.Route{route})
			res := e.messages(t, nil, `{"model":"m","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":8000},"messages":[{"role":"user","content":"x"}]}`)
			if res.status != http.StatusOK {
				t.Fatalf("status %d: %s", res.status, res.body)
			}
			thinking := up.field("thinking")
			var got struct {
				BudgetTokens int `json:"budget_tokens"`
			}
			_ = json.Unmarshal([]byte(thinking), &got)
			if up.field("max_tokens") != tc.wantMax || got.BudgetTokens != tc.wantBudget || (tc.wantBudget == 0 && thinking != "") {
				t.Fatalf("max_tokens %s, thinking %q upstream", up.field("max_tokens"), thinking)
			}
		})
	}
}
