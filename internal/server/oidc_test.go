package server_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/auth/authtest"
	"github.com/raven-clown/transponder/internal/provider/echo"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/server"
	"github.com/raven-clown/transponder/internal/telemetry"
)

const messagesPing = `{"model":"claude-test","max_tokens":16,"messages":[{"role":"user","content":"ping"}]}`

// setupOIDC starts a gateway that accepts API keys and tokens from a local identity provider.
func setupOIDC(t *testing.T) (*env, *authtest.IDP) {
	t.Helper()
	return setupOIDCRoutes(t, echoRoutes(echo.New("echo")))
}

// setupOIDCRoutes is setupOIDC over the given routes.
func setupOIDCRoutes(t *testing.T, routes []router.Route) (*env, *authtest.IDP) {
	t.Helper()
	p := authtest.NewIDP(t)
	p.NewKey("k1")
	o, err := auth.NewOIDC(auth.OIDCConfig{Issuer: p.Issuer(), Audience: authtest.Audience, TeamsClaim: "groups", Client: p.Client()})
	if err != nil {
		t.Fatal(err)
	}
	e := setupDeps(t, routes, func(d *server.Deps) { d.Auth = d.Auth.WithOIDC(o) })
	return e, p
}

func TestTokenCaller(t *testing.T) {
	tests := map[string]struct {
		path, header, prefix, body string
	}{
		"chat with a bearer token":   {"/v1/chat/completions", "Authorization", "Bearer ", ping},
		"messages with x-api-key":    {"/v1/messages", "x-api-key", "", messagesPing},
		"messages with a bearer":     {"/v1/messages", "Authorization", "Bearer ", messagesPing},
		"embeddings with a bearer":   {"/v1/embeddings", "Authorization", "Bearer ", `{"model":"e","input":"x"}`},
		"chat with x-api-key header": {"/v1/chat/completions", "x-api-key", "", ping},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			e, p := setupOIDC(t)
			res, err := e.doPath(http.MethodPost, tt.path, map[string]string{tt.header: tt.prefix + p.Token(p.Claims())}, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			if res.status != http.StatusOK {
				t.Fatalf("status = %d, body %s", res.status, res.body)
			}
			recs := e.usage(t)
			if len(recs) != 1 || recs[0].User != "alice@example.com" || recs[0].Key != "" || !slices.Equal(recs[0].Teams, []string{"platform", "ml"}) {
				t.Fatalf("records = %+v", recs)
			}
		})
	}
}

func TestTokenRefused(t *testing.T) {
	e, p := setupOIDC(t)
	expired := p.Claims()
	expired["exp"] = time.Now().Add(-time.Hour).Unix()
	elsewhere := p.Claims()
	elsewhere["aud"] = "logbook"
	tests := map[string]struct {
		path, body, token, wantType string
	}{
		"expired, openai shape":         {"/v1/chat/completions", ping, p.Token(expired), "invalid_request_error"},
		"wrong audience, openai shape":  {"/v1/chat/completions", ping, p.Token(elsewhere), "invalid_request_error"},
		"expired, anthropic shape":      {"/v1/messages", messagesPing, p.Token(expired), "authentication_error"},
		"signed by a stranger":          {"/v1/chat/completions", ping, authtest.Sign(t, "ES256", authtest.ECKey(t), "k1", p.Claims()), "invalid_request_error"},
		"token for the usage endpoint":  {"/v1/usage", "", p.Token(expired), "invalid_request_error"},
		"token for the models endpoint": {"/v1/models", "", p.Token(expired), "invalid_request_error"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			method := http.MethodPost
			if tt.body == "" {
				method = http.MethodGet
			}
			res, err := e.doPath(method, tt.path, map[string]string{"Authorization": "Bearer " + tt.token}, tt.body)
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Error struct {
					Type string `json:"type"`
				} `json:"error"`
			}
			if err := json.Unmarshal(res.body, &body); err != nil {
				t.Fatalf("decoding %q: %v", res.body, err)
			}
			if res.status != http.StatusUnauthorized || body.Error.Type != tt.wantType {
				t.Fatalf("status = %d, body %s", res.status, res.body)
			}
		})
	}
	if n := len(e.usage(t)); n != 0 {
		t.Fatalf("records = %d, want none", n)
	}
}

func TestIdentityProviderDown(t *testing.T) {
	e, p := setupOIDC(t)
	p.Set(func(p *authtest.IDP) { p.Status = http.StatusBadGateway })
	res, err := e.do(http.MethodPost, map[string]string{"Authorization": "Bearer " + p.Token(p.Claims())}, ping)
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusServiceUnavailable || errorCode(t, res) != "auth_unavailable" || res.header.Get("Retry-After") == "" {
		t.Fatalf("status = %d, headers %v, body %s", res.status, res.header, res.body)
	}
	if res.header.Get("X-Usage-Cost-USD") != "0.000000" {
		t.Fatalf("headers %v", res.header)
	}
	// API keys do not depend on the identity provider.
	if res := e.post(t, ping); res.status != http.StatusOK {
		t.Fatalf("api key while the provider is down: status = %d, body %s", res.status, res.body)
	}
}

func TestStoreErrorWhileAuthenticating(t *testing.T) {
	var logs logBuffer
	p := authtest.NewIDP(t)
	p.NewKey("k1")
	o, err := auth.NewOIDC(auth.OIDCConfig{Issuer: p.Issuer(), Audience: authtest.Audience, Client: p.Client()})
	if err != nil {
		t.Fatal(err)
	}
	e := setupDeps(t, echoRoutes(echo.New("echo")), func(d *server.Deps) {
		d.Auth = d.Auth.WithOIDC(o)
		d.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	if err := e.db.Close(); err != nil {
		t.Fatal(err)
	}
	// Both dialects call a 503 api_error; the code tells it apart from a provider's.
	tests := []struct {
		method, path, body string
	}{
		{http.MethodPost, "/v1/chat/completions", ping},
		{http.MethodPost, "/v1/responses", `{"model":"echo-1","input":"ping"}`},
		{http.MethodPost, "/v1/embeddings", `{"model":"e","input":"x"}`},
		{http.MethodGet, "/v1/models", ""},
		{http.MethodGet, "/v1/usage", ""},
		{http.MethodGet, "/metrics", ""},
		{http.MethodPost, "/v1/messages", messagesPing},
		{http.MethodPost, "/v1/messages/count_tokens", messagesPing},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			for _, header := range []string{"Authorization", "x-api-key"} {
				value := e.key
				if header == "Authorization" {
					value = "Bearer " + value
				}
				res, err := e.doPath(tt.method, tt.path, map[string]string{header: value}, tt.body)
				if err != nil {
					t.Fatal(err)
				}
				var body struct {
					Error struct {
						Type string `json:"type"`
						Code string `json:"code"`
					} `json:"error"`
				}
				if err := json.Unmarshal(res.body, &body); err != nil {
					t.Fatalf("decoding %q: %v", res.body, err)
				}
				if res.status != http.StatusServiceUnavailable || body.Error.Code != "store_unavailable" || body.Error.Type != "api_error" || res.header.Get("Retry-After") != "5" {
					t.Fatalf("%s: status = %d, headers %v, body %s", header, res.status, res.header, res.body)
				}
			}
		})
	}
	// An outage the caller can wait out is a warning, not an error.
	if strings.Contains(logs.String(), `"level":"ERROR"`) || !strings.Contains(logs.String(), `"level":"WARN"`) {
		t.Fatalf("logs:\n%s", logs.String())
	}

	// A token is checked without the store, so its caller is still served.
	res, err := e.do(http.MethodPost, map[string]string{"Authorization": "Bearer " + p.Token(p.Claims())}, ping)
	if err != nil {
		t.Fatal(err)
	}
	if res.status != http.StatusOK {
		t.Fatalf("token caller: status = %d, body %s", res.status, res.body)
	}
}

// TestCallerLeavesDuringKeyLookup checks that a caller who left while their key was looked up
// is not logged as an error: the store is fine, the caller is gone.
func TestCallerLeavesDuringKeyLookup(t *testing.T) {
	var logs logBuffer
	m := telemetry.NewMetrics("test")
	e := setupDeps(t, echoRoutes(echo.New("echo")), func(d *server.Deps) {
		d.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		d.Metrics = m
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(ping))
	req.Header.Set("Authorization", "Bearer "+e.key)
	rec := httptest.NewRecorder()
	e.srv.Config.Handler.ServeHTTP(rec, req)
	out := logs.String()
	if strings.Contains(out, `"level":"ERROR"`) || strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, "caller left") {
		t.Fatalf("logs:\n%s", out)
	}
	// Counted as a caller gone, like any other, so dashboards do not show an outage.
	scrape := httptest.NewRecorder()
	m.Handler().ServeHTTP(scrape, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	got := scrape.Body.String()
	if rec.Code != 499 || !strings.Contains(got, `transponder_requests_total{endpoint="chat.completions",route="",provider="",model="",code="499"} 1`) || strings.Contains(got, `code="503"`) {
		t.Fatalf("status %d, metrics:\n%s", rec.Code, got)
	}
}
