package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/limits"
	"github.com/raven-clown/transponder/internal/pricing"
	"github.com/raven-clown/transponder/internal/provider/echo"
	oaprovider "github.com/raven-clown/transponder/internal/provider/openai"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/server"
	"github.com/raven-clown/transponder/internal/store"
	"github.com/raven-clown/transponder/internal/store/sqlite"
	"github.com/raven-clown/transponder/internal/tokens"
)

func setupLimited(t *testing.T, routes []router.Route, cfg limits.Config) *env {
	t.Helper()
	return setupLimitedStore(t, routes, cfg, limits.NewMemoryStore())
}

func setupLimitedStore(t *testing.T, routes []router.Route, cfg limits.Config, counters limits.Store) *env {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	plain, hash, last4, err := auth.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateKey(ctx, store.APIKey{OrgID: store.DefaultOrg, Name: "alice", Hash: hash, Last4: last4, Role: string(auth.RoleMember), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.New(server.Deps{
		Auth:    auth.NewAuthenticator(db, time.Now),
		Router:  router.New(routes),
		Prices:  pricing.Default(),
		Usage:   db,
		Logger:  slog.New(slog.NewJSONHandler(io.Discard, nil)),
		Now:     time.Now,
		Limiter: limits.New(cfg, counters, time.Now),
	}))
	t.Cleanup(srv.Close)
	return &env{srv: srv, db: db, key: plain}
}

func oneProfile(edit func(*limits.Profile)) limits.Config {
	p := limits.Profile{Name: "p"}
	edit(&p)
	return limits.Config{Profiles: []limits.Profile{p}, DefaultProfile: "p"}
}

// downStore is a shared counter store that cannot be reached.
type downStore struct{}

var errDown = errors.New("connection refused")

func (downStore) Add(context.Context, string, int64, int64, limits.Window, time.Time) (limits.Result, error) {
	return limits.Result{}, errDown
}
func (downStore) Adjust(context.Context, string, int64, limits.Window, time.Time) error {
	return errDown
}
func (downStore) Used(context.Context, string, limits.Window, time.Time) (int64, error) {
	return 0, errDown
}
func (downStore) Take(context.Context, string, int64, limits.Rate, time.Time) (limits.Bucket, error) {
	return limits.Bucket{}, errDown
}
func (downStore) Settle(context.Context, string, int64, limits.Rate, time.Time) error { return errDown }
func (downStore) Acquire(context.Context, string, int64) (bool, func(), error) {
	return false, func() {}, errDown
}

func TestLimitStoreDown(t *testing.T) {
	cfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 1e9}}}
	routes := echoRoutes(echo.New("echo"))

	deny := setupLimitedStore(t, routes, cfg, &limits.Failover{Shared: downStore{}, Local: limits.NewMemoryStore(), Deny: true})
	res := deny.post(t, ping)
	if res.status != http.StatusServiceUnavailable || errorCode(t, res) != "overloaded" || res.header.Get("Retry-After") != "1" {
		t.Fatalf("deny: status %d, headers %v: %s", res.status, res.header, res.body)
	}
	res = deny.messages(t, nil, `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	if res.status != http.StatusServiceUnavailable || anthropicErrorType(t, res) != "api_error" {
		t.Fatalf("deny messages: status %d: %s", res.status, res.body)
	}

	local := setupLimitedStore(t, routes, cfg, &limits.Failover{Shared: downStore{}, Local: limits.NewMemoryStore()})
	if res := local.post(t, ping); res.status != http.StatusOK {
		t.Fatalf("local: status %d: %s", res.status, res.body)
	}
}

func TestBudgetDenied(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1000000,"completion_tokens":0}}`)
	})
	cfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 100_000_000}}}
	e := setupLimited(t, []router.Route{openaiRoute("*", "gpt-4o-mini", up)}, cfg)
	if res := e.post(t, ping); res.status != 200 {
		t.Fatalf("first call %d: %s", res.status, res.body)
	}
	res := e.post(t, ping)
	if res.status != http.StatusPaymentRequired || errorCode(t, res) != "budget_exceeded" || !strings.Contains(string(res.body), "0.10 USD monthly") {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	res = e.messages(t, nil, `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	if res.status != http.StatusPaymentRequired || anthropicErrorType(t, res) != "billing_error" {
		t.Fatalf("messages %d: %s", res.status, res.body)
	}
	if n := len(e.usage(t)); n != 1 {
		t.Fatalf("denied calls were recorded: %d records", n)
	}
}

// A budget of 0 refuses paid calls only: a route whose targets are all free still answers.
func TestZeroBudgetPassesFreeRoute(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, okChat)
	})
	local := router.Target{Provider: echo.New("local"), Type: "echo", Free: true}
	paid := openaiRoute("paid", "gpt-4o-mini", up)
	// A free first target with a paid fallback may bill, so it needs room in the budget.
	mixed := openaiRoute("mixed", "gpt-4o-mini", up)
	mixed.Targets = append([]router.Target{local}, mixed.Targets...)
	free := router.Route{Match: "*", Targets: []router.Target{local}}
	cfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 0}}}
	e := setupLimited(t, []router.Route{paid, mixed, free}, cfg)
	for name, res := range map[string]result{
		"chat":       e.post(t, ping),
		"stream":     e.post(t, `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
		"messages":   e.messages(t, nil, `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`),
		"embeddings": e.embed(t, e.auth(), `{"model":"m","input":"hi"}`),
	} {
		if res.status != http.StatusOK {
			t.Fatalf("free route, %s: status %d: %s", name, res.status, res.body)
		}
	}
	for _, model := range []string{"paid", "mixed"} {
		res := e.post(t, `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
		if res.status != http.StatusPaymentRequired || errorCode(t, res) != "budget_exceeded" {
			t.Fatalf("%s route: status %d: %s", model, res.status, res.body)
		}
	}
}

// A paid target whose model has no price estimates a cost of 0, and is still refused by a
// budget of 0: only free targets pass it.
func TestZeroBudgetRefusesUnpricedPaidRoute(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, okChat)
	})
	cfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 0}}}
	e := setupLimited(t, []router.Route{openaiRoute("*", "a-model-with-no-price", up)}, cfg)
	res := e.post(t, ping)
	if res.status != http.StatusPaymentRequired || errorCode(t, res) != "budget_exceeded" {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
}

func TestRequestRateDenied(t *testing.T) {
	r := limits.Rate{N: 1, Per: time.Minute}
	e := setupLimited(t, echoRoutes(echo.New("echo")), oneProfile(func(p *limits.Profile) { p.RequestRate = &r }))
	res := e.post(t, ping)
	if res.status != 200 || res.header.Get("RateLimit-Policy") != `"requests";q=1;w=60` || res.header.Get("RateLimit") == "" {
		t.Fatalf("first call %d, headers %v", res.status, res.header)
	}
	res = e.post(t, ping)
	if res.status != http.StatusTooManyRequests || errorCode(t, res) != "rate_limited" || res.header.Get("Retry-After") != "60" {
		t.Fatalf("status %d, headers %v: %s", res.status, res.header, res.body)
	}
}

func TestInputTooLarge(t *testing.T) {
	e := setupLimited(t, echoRoutes(echo.New("echo")), oneProfile(func(p *limits.Profile) { p.MaxInputTokens = 10 }))
	res := e.post(t, `{"model":"m","messages":[{"role":"user","content":"`+strings.Repeat("สวัสดี", 3)+`"}]}`)
	if res.status != http.StatusBadRequest || errorCode(t, res) != "input_too_large" {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
}

func TestOutputCaps(t *testing.T) {
	var got map[string]json.RawMessage
	capture := func(body string) *httptest.Server {
		return upstream(t, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got = nil
			_ = json.Unmarshal(b, &got)
			_, _ = io.WriteString(w, body)
		})
	}
	cfg := oneProfile(func(p *limits.Profile) { p.MaxOutputTokens, p.MaxReasoningTokens = 100, 50 })
	oaBody := `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`

	e := setupLimited(t, []router.Route{openaiRoute("*", "", capture(oaBody))}, cfg)
	e.post(t, `{"model":"m","max_tokens":5000,"messages":[{"role":"user","content":"x"}]}`)
	if string(got["max_tokens"]) != "100" {
		t.Fatalf("max_tokens not lowered: %v", got)
	}
	e.post(t, `{"model":"m","max_tokens":20,"messages":[{"role":"user","content":"x"}]}`)
	if string(got["max_tokens"]) != "20" {
		t.Fatalf("max_tokens raised: %v", got)
	}
	e.post(t, ping)
	if string(got["max_completion_tokens"]) != "100" {
		t.Fatalf("OpenAI's limit not set when missing: %v", got)
	}

	an := capture(`{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	e = setupLimited(t, []router.Route{anthropicRoute("*", "", an)}, oneProfile(func(p *limits.Profile) { p.MaxOutputTokens, p.MaxReasoningTokens = 100, 2000 }))
	e.messages(t, nil, `{"model":"m","max_tokens":4000,"thinking":{"type":"enabled","budget_tokens":3000},"messages":[{"role":"user","content":"x"}]}`)
	var thinking struct {
		BudgetTokens int `json:"budget_tokens"`
	}
	_ = json.Unmarshal(got["thinking"], &thinking)
	if string(got["max_tokens"]) != "100" || got["thinking"] != nil || thinking.BudgetTokens != 0 {
		t.Fatalf("anthropic caps not applied: %v", got)
	}
}

func TestSettleAndRelease(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":900,"completion_tokens":0}}`)
	})
	cfg := oneProfile(func(p *limits.Profile) { p.TokensPerDay, p.Concurrency = 1000, 1 })
	e := setupLimited(t, []router.Route{openaiRoute("ok", "", up), {Match: "echo", Targets: []router.Target{{Provider: echo.New("echo"), Type: "echo"}}}}, cfg)
	if res := e.post(t, `{"model":"echo","max_tokens":1,"messages":[{"role":"user","content":[{"type":"image_url"}]}]}`); res.status != 400 {
		t.Fatalf("bad request %d: %s", res.status, res.body)
	}
	if res := e.post(t, `{"model":"ok","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`); res.status != 200 {
		t.Fatalf("slot or reservation not given back: %d %s", res.status, res.body)
	}
	res := e.post(t, `{"model":"ok","max_tokens":200,"messages":[{"role":"user","content":"hi"}]}`)
	if res.status != http.StatusPaymentRequired || errorCode(t, res) != "quota_exceeded" {
		t.Fatalf("real usage not settled: %d %s", res.status, res.body)
	}
}

func TestInputEstimateCountsTools(t *testing.T) {
	e := setupLimited(t, echoRoutes(echo.New("echo")), oneProfile(func(p *limits.Profile) { p.MaxInputTokens = 100 }))
	big := strings.Repeat("describe ", 200)
	res := e.post(t, `{"model":"m","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","description":"`+big+`"}}]}`)
	if res.status != http.StatusBadRequest || errorCode(t, res) != "input_too_large" {
		t.Fatalf("a large tool description slipped past: %d %s", res.status, res.body)
	}
	res, err := e.doPath(http.MethodPost, "/v1/embeddings", e.auth(), `{"model":"m","input":[[`+strings.Repeat("1,", 200)+`1]]}`)
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusBadRequest || errorCode(t, res) != "input_too_large" {
		t.Fatalf("token-array embeddings slipped past: %d %s", res.status, res.body)
	}
}

func TestCapsDropCaseVariants(t *testing.T) {
	var got map[string]json.RawMessage
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, `{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	e := setupLimited(t, []router.Route{anthropicRoute("*", "", up)}, oneProfile(func(p *limits.Profile) { p.MaxOutputTokens = 2048 }))
	e.messages(t, nil, `{"model":"m","max_tokens":16000,"Max_Tokens":99999,"thinking":{"type":"enabled","budget_tokens":8000},"messages":[{"role":"user","content":"x"}]}`)
	if _, ok := got["Max_Tokens"]; ok {
		t.Fatalf("case variant reached the provider: %v", got)
	}
	var thinking struct {
		BudgetTokens int `json:"budget_tokens"`
	}
	_ = json.Unmarshal(got["thinking"], &thinking)
	if string(got["max_tokens"]) != "2048" || thinking.BudgetTokens != 2047 {
		t.Fatalf("thinking budget not kept under max_tokens: %v", got)
	}
	e.messages(t, nil, `{"model":"m","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":8000},"messages":[{"role":"user","content":"x"}]}`)
	e = setupLimited(t, []router.Route{anthropicRoute("*", "", up)}, oneProfile(func(p *limits.Profile) { p.MaxOutputTokens = 900 }))
	e.messages(t, nil, `{"model":"m","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":8000},"messages":[{"role":"user","content":"x"}]}`)
	if _, ok := got["thinking"]; ok {
		t.Fatalf("a thinking budget under 1024 was sent: %v", got)
	}
}

func TestNChoicesReserveMore(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	e := setupLimited(t, []router.Route{openaiRoute("*", "", up)}, oneProfile(func(p *limits.Profile) { p.TokensPerDay = 1000 }))
	res := e.post(t, `{"model":"m","n":5,"max_tokens":300,"messages":[{"role":"user","content":"x"}]}`)
	if res.status != http.StatusPaymentRequired {
		t.Fatalf("n=5 at 300 tokens each passed a 1000-token allowance: %d", res.status)
	}
}

func TestInputEstimateCountsTextThatLooksLikeData(t *testing.T) {
	e := setupLimited(t, []router.Route{anthropicRoute("*", "", statusUpstream(t, 500, `{}`))}, oneProfile(func(p *limits.Profile) { p.MaxInputTokens = 100 }))
	big := strings.Repeat("word ", 200)
	for name, body := range map[string]string{
		"text document":         `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"document","source":{"type":"text","media_type":"text/plain","data":"` + big + `"}}]}]}`,
		"text starting data:":   `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"data:` + big + `"}]}`,
		"text under signature?": `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"text","text":"` + big + `"}]}]}`,
	} {
		res := e.messages(t, nil, body)
		if res.status != http.StatusBadRequest || !strings.Contains(string(res.body), "over the limit") {
			t.Fatalf("%s slipped past: %d %s", name, res.status, res.body)
		}
	}
	// Each image is 20,000 characters of base64, 5,000 tokens if it were read as text, and
	// counts as tokens.Image instead.
	e = setupLimited(t, []router.Route{anthropicRoute("*", "", statusUpstream(t, 500, `{}`))}, oneProfile(func(p *limits.Profile) { p.MaxInputTokens = 2*tokens.Image + 100 }))
	data := strings.Repeat("QUJD", 5000)
	small := `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + data + `"}}]}]}`
	if res := e.messages(t, nil, small); res.status == http.StatusBadRequest {
		t.Fatalf("base64 images counted as text: %s", res.body)
	}
}

func TestInputEstimateCountsImages(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	e := setupLimited(t, []router.Route{openaiRoute("*", "", up)}, oneProfile(func(p *limits.Profile) { p.MaxInputTokens = 2*tokens.Image + 100 }))
	image := `{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}`
	block := `{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}`
	tests := []struct {
		name, path, content string
		status              int
	}{
		{"two images fit", "/v1/chat/completions", image + "," + image, http.StatusOK},
		{"three images are over the limit", "/v1/chat/completions", image + "," + image + "," + image, http.StatusBadRequest},
		{"three image blocks are over the limit", "/v1/messages", block + "," + block + "," + block, http.StatusBadRequest},
		// A tool schema may use the word image as a type without being a picture.
		{"an object of type image without a source is not one", "/v1/chat/completions", image + "," + image + `,{"type":"text","text":"{\"type\":\"image\"}"}`, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := e.doPath(http.MethodPost, tt.path, e.auth(), `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":[`+tt.content+`]}]}`)
			if err != nil {
				t.Fatal(err)
			}
			if res.status != tt.status {
				t.Fatalf("status %d, want %d: %s", res.status, tt.status, res.body)
			}
			if tt.status == http.StatusBadRequest && !strings.Contains(string(res.body), "over the limit") {
				t.Fatalf("refused for another reason: %s", res.body)
			}
		})
	}
}

func TestRequestedMaxIgnoresCase(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	e := setupLimited(t, []router.Route{openaiRoute("*", "", up)}, oneProfile(func(p *limits.Profile) { p.TokensPerDay = 1000 }))
	res := e.post(t, `{"model":"m","max_tokens":10,"Max_Tokens":50000,"messages":[{"role":"user","content":"x"}]}`)
	if res.status != http.StatusPaymentRequired {
		t.Fatalf("a case-variant max_tokens was not reserved: %d", res.status)
	}
}

func TestUnreadableThinkingBudgetDropped(t *testing.T) {
	var got map[string]json.RawMessage
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, `{"type":"message","content":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	e := setupLimited(t, []router.Route{anthropicRoute("*", "", up)}, oneProfile(func(p *limits.Profile) { p.MaxReasoningTokens = 2000 }))
	e.messages(t, nil, `{"model":"m","max_tokens":16000,"thinking":{"type":"enabled","budget_tokens":"lots"},"messages":[{"role":"user","content":"x"}]}`)
	if _, ok := got["thinking"]; ok {
		t.Fatalf("thinking with an unreadable budget passed a reasoning cap: %v", got)
	}
}

func TestAnthropicDenialCarriesCode(t *testing.T) {
	cfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 1}}}
	e := setupLimited(t, echoRoutes(echo.New("echo")), cfg)
	res := e.messages(t, nil, `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	if res.status != http.StatusPaymentRequired && res.status != 200 {
		t.Fatalf("status %d", res.status)
	}
	upCfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 1}}}
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"type":"message","content":[],"usage":{"input_tokens":1000000,"output_tokens":1}}`)
	})
	e = setupLimited(t, []router.Route{anthropicRoute("*", "claude-sonnet-5-5", up)}, upCfg)
	e.messages(t, nil, `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`)
	res = e.messages(t, nil, `{"model":"m","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`)
	var body struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.body, &body); err != nil || res.status != 402 || body.Error.Type != "billing_error" || body.Error.Code != "budget_exceeded" {
		t.Fatalf("%d %s", res.status, res.body)
	}
}

func TestCapStripsVariantsOfBothFields(t *testing.T) {
	var got map[string]json.RawMessage
	up := upstream(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	})
	ollamaLike := router.Route{Match: "*", Targets: []router.Target{{Provider: oaprovider.New(oaprovider.Options{Name: "local", BaseURL: up.URL}), Type: "ollama"}}}
	e := setupLimited(t, []router.Route{ollamaLike}, oneProfile(func(p *limits.Profile) { p.MaxOutputTokens = 100 }))
	e.post(t, `{"model":"m","Max_Completion_Tokens":99999,"messages":[{"role":"user","content":"x"}]}`)
	if _, ok := got["Max_Completion_Tokens"]; ok || string(got["max_tokens"]) != "100" {
		t.Fatalf("upstream body %v", got)
	}
}

// While the counters cannot be read under deny, /v1/usage answers as a call does, instead of
// showing the whole budget as left.
func TestUsageWhenTheStoreFails(t *testing.T) {
	cfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 1e9}}}
	e := setupLimitedStore(t, echoRoutes(echo.New("echo")), cfg, &limits.Failover{Shared: downStore{}, Local: limits.NewMemoryStore(), Deny: true})
	res, err := e.doPath(http.MethodGet, "/v1/usage", e.auth(), "")
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusServiceUnavailable || errorCode(t, res) != "overloaded" || res.header.Get("Retry-After") != "1" {
		t.Fatalf("status %d, headers %v: %s", res.status, res.header, res.body)
	}
}

// leavingStore is a caller hanging up while its counters are read.
type leavingStore struct {
	*limits.MemoryStore
	cancel context.CancelFunc
}

func (s leavingStore) Used(ctx context.Context, _ string, _ limits.Window, _ time.Time) (int64, error) {
	s.cancel()
	return 0, ctx.Err()
}

// A caller who leaves while /v1/usage reads the counters is gone, not facing an outage.
func TestUsageCallerLeaves(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := limits.Config{Budgets: []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 1e9}}}
	e := setupLimitedStore(t, echoRoutes(echo.New("echo")), cfg, leavingStore{limits.NewMemoryStore(), cancel})
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/usage", nil)
	req.Header.Set("Authorization", "Bearer "+e.key)
	rec := httptest.NewRecorder()
	e.srv.Config.Handler.ServeHTTP(rec, req)
	if rec.Code != 499 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

func TestUsageEndpoint(t *testing.T) {
	up := upstream(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"x"}}],"usage":{"prompt_tokens":1000,"completion_tokens":500}}`)
	})
	cfg := oneProfile(func(p *limits.Profile) { p.TokensPerDay = 100000 })
	cfg.Budgets = []limits.Budget{{Subject: "user:*", Window: limits.Month, LimitNUSD: 20_000_000_000}}
	e := setupLimited(t, []router.Route{openaiRoute("*", "gpt-4o-mini", up)}, cfg)
	e.post(t, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)

	res, err := e.doPath(http.MethodGet, "/v1/usage", e.auth(), "")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Object  string `json:"object"`
		Subject string `json:"subject"`
		Limits  []struct {
			Type         string `json:"type"`
			Subject      string `json:"subject"`
			Period       string `json:"period"`
			Limit        *int64 `json:"limit"`
			Used         *int64 `json:"used"`
			Remaining    *int64 `json:"remaining"`
			LimitUSD     string `json:"limit_usd"`
			UsedUSD      string `json:"used_usd"`
			RemainingUSD string `json:"remaining_usd"`
			ResetsAt     string `json:"resets_at"`
		} `json:"limits"`
	}
	if err := json.Unmarshal(res.body, &body); err != nil || res.status != http.StatusOK {
		t.Fatalf("status %d: %s", res.status, res.body)
	}
	if body.Object != "usage" || body.Subject != "user:alice" || len(body.Limits) != 2 {
		t.Fatalf("body %s", res.body)
	}
	tok, usd := body.Limits[0], body.Limits[1]
	if tok.Type != "tokens" || tok.Period != "daily" || *tok.Limit != 100000 || *tok.Used != 1500 || *tok.Remaining != 98500 || tok.ResetsAt == "" || tok.LimitUSD != "" {
		t.Fatalf("tokens rule %s", res.body)
	}
	if usd.Type != "budget" || usd.Period != "monthly" || usd.LimitUSD != "20.000000" || usd.UsedUSD != "0.000450" || usd.RemainingUSD != "19.999550" || usd.Limit != nil {
		t.Fatalf("budget rule %s", res.body)
	}

	if res, _ := e.doPath(http.MethodGet, "/v1/usage", nil, ""); res.status != http.StatusUnauthorized {
		t.Fatalf("no key: %d", res.status)
	}
	plain := setup(t, echo.New("echo"))
	res, err = plain.doPath(http.MethodGet, "/v1/usage", plain.auth(), "")
	if err != nil || res.status != http.StatusOK || string(res.body) != `{"object":"usage","subject":"user:alice","limits":[]}` {
		t.Fatalf("no limits: %d %s %v", res.status, res.body, err)
	}
}
