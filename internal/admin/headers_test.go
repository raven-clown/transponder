package admin

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/secrets"
	"github.com/raven-clown/transponder/internal/store"
)

const gatewayToken = "Bearer gateway-secret-9876"

// runtimeHeaders returns the headers the loaded config gives provider name.
func runtimeHeaders(t *testing.T, e *env, box *secrets.Box, name string) (string, map[string]string) {
	t.Helper()
	rc, err := Runtime(context.Background(), e.db, box, e.file)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rc.Providers {
		if p.Name == name {
			return p.APIKey, p.Headers
		}
	}
	t.Fatalf("no provider %q in %+v", name, rc.Providers)
	return "", nil
}

func TestProviderHeaders(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	body := e.create(t, "/providers", map[string]any{"name": "cf", "type": "cloudflare", "base_url": "https://gateway.example/v1/a/b/compat",
		"api_key": "sk-provider-1234", "headers": map[string]string{"cf-aig-authorization": gatewayToken, "X-Title": "app"}})
	h := body["headers"].(map[string]any)
	if len(h) != 2 || h["cf-aig-authorization"].(map[string]any)["last4"] != "9876" || h["cf-aig-authorization"].(map[string]any)["set"] != true ||
		h["X-Title"].(map[string]any)["set"] != true || h["X-Title"].(map[string]any)["last4"] != nil {
		t.Fatalf("headers %v", body["headers"])
	}
	it, err := e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "cf")
	if err != nil || strings.Contains(it.Secret+string(it.Body), "gateway-secret") || strings.Contains(it.Secret+string(it.Body), "sk-provider") {
		t.Fatalf("stored %+v, %v", it, err)
	}
	if strings.Contains(string(it.Body), "v1.") {
		t.Fatalf("the body holds a sealed value, which would go into the audit log: %s", it.Body)
	}
	// The key stays where an older version reads it; the header values are apart.
	if !strings.HasPrefix(it.Secret, "v1.") || !strings.Contains(it.SecretHeaders, `"cf-aig-authorization":"v1.`) || strings.Contains(it.SecretHeaders, "gateway-secret") {
		t.Fatalf("secret %q, secret headers %q", it.Secret, it.SecretHeaders)
	}
	key, headers := runtimeHeaders(t, e, e.box, "cf")
	if key != "sk-provider-1234" || !maps.Equal(headers, map[string]string{"cf-aig-authorization": gatewayToken, "X-Title": "app"}) {
		t.Fatalf("runtime key %q headers %v", key, headers)
	}
	recs, _ := e.db.ListAudit(ctx, store.AuditQuery{OrgID: store.DefaultOrg, Limit: 10})
	if len(recs) != 1 || strings.Contains(string(recs[0].Diff), "gateway-secret") {
		t.Fatalf("audit %+v", recs)
	}
	if get := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/providers/cf", nil)); len(get["headers"].(map[string]any)) != 2 {
		t.Fatalf("get %v", get)
	}

	// A header can be set and dropped one at a time; the others and the key stay.
	body = decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/cf", map[string]any{"headers": map[string]any{"X-Title": nil, "HTTP-Referer": "https://example.com"}}))
	if h := body["headers"].(map[string]any); len(h) != 2 || h["HTTP-Referer"] == nil || h["X-Title"] != nil || h["cf-aig-authorization"] == nil {
		t.Fatalf("patched headers %v", body["headers"])
	}
	key, headers = runtimeHeaders(t, e, e.box, "cf")
	if key != "sk-provider-1234" || !maps.Equal(headers, map[string]string{"cf-aig-authorization": gatewayToken, "HTTP-Referer": "https://example.com"}) {
		t.Fatalf("runtime key %q headers %v", key, headers)
	}
	// A header given again in another case replaces the stored one instead of adding a second.
	decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/cf", map[string]any{"headers": map[string]any{"http-referer": "https://example.org"}}))
	if _, headers = runtimeHeaders(t, e, e.box, "cf"); len(headers) != 2 || headers["http-referer"] != "https://example.org" {
		t.Fatalf("headers after a case change %v", headers)
	}

	// Stored headers do not follow the provider to another host unless they are sent again.
	wantError(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/cf", map[string]any{"base_url": "https://attacker.example.com/v1", "api_key": "sk-provider-1234"}),
		http.StatusBadRequest, "invalid", "headers")
	body = decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/cf",
		map[string]any{"base_url": "https://other.example/v1", "api_key": "sk-provider-1234", "headers": map[string]any{"cf-aig-authorization": gatewayToken}}))
	// On a move the headers sent are the ones kept: http-referer was not sent, so it is gone.
	if h := body["headers"].(map[string]any); len(h) != 1 || h["cf-aig-authorization"] == nil {
		t.Fatalf("headers sent again %v", h)
	}

	// headers: null drops them all; the key stays, stored as before headers existed.
	body = decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/cf", map[string]any{"headers": nil}))
	if h, ok := body["headers"].(map[string]any); !ok || len(h) != 0 {
		t.Fatalf("headers after null %v", body["headers"])
	}
	if it, _ := e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "cf"); !strings.HasPrefix(it.Secret, "v1.") || it.SecretHeaders != "" {
		t.Fatalf("secret %q, secret headers %q; want the plain sealed key and no headers", it.Secret, it.SecretHeaders)
	}
	if key, headers = runtimeHeaders(t, e, e.box, "cf"); key != "sk-provider-1234" || len(headers) != 0 {
		t.Fatalf("runtime key %q headers %v", key, headers)
	}

	// Headers without a key.
	e.create(t, "/providers", map[string]any{"name": "proxy", "type": "vllm", "base_url": "https://proxy.example/v1", "headers": map[string]string{"X-Proxy-Key": "proxy-secret-5555"}})
	if key, headers = runtimeHeaders(t, e, e.box, "proxy"); key != "" || headers["X-Proxy-Key"] != "proxy-secret-5555" {
		t.Fatalf("runtime key %q headers %v", key, headers)
	}
	if it, _ := e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "proxy"); it.Secret != "" || it.SecretHeaders == "" {
		t.Fatalf("secret %q, secret headers %q", it.Secret, it.SecretHeaders)
	}
	if body := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/providers/proxy", nil)); body["api_key"].(map[string]any)["set"] != false {
		t.Fatalf("provider with headers only %v", body)
	}
}

// An older version reads only the secret column and writes the body back without the header
// names, leaving secret_headers as it was. The headers it dropped must not be sent, as they
// may have been meant for another host.
func TestProviderHeadersAfterOlderVersionWrite(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.create(t, "/providers", map[string]any{"name": "cf", "type": "cloudflare", "base_url": "https://gateway.example/v1/a/b/compat",
		"api_key": "sk-provider-1234", "headers": map[string]string{"cf-aig-authorization": gatewayToken}})
	it, err := e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "cf")
	if err != nil {
		t.Fatal(err)
	}
	it.Body = []byte(`{"type":"cloudflare","base_url":"https://other.example/v1","api_key_last4":"1234","api_key_set":true}`)
	it.UpdatedAt = time.Now()
	if _, err := e.db.UpdateConfigItem(ctx, it, it.Version); err != nil {
		t.Fatal(err)
	}
	if it, _ := e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "cf"); it.SecretHeaders == "" {
		t.Fatal("secret_headers was cleared; the test no longer models an older version's write")
	}
	if key, headers := runtimeHeaders(t, e, e.box, "cf"); key != "sk-provider-1234" || len(headers) != 0 {
		t.Fatalf("runtime key %q headers %v; want the key and no headers", key, headers)
	}
	if body := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/providers/cf", nil)); len(body["headers"].(map[string]any)) != 0 {
		t.Fatalf("get %v", body)
	}
	// The next write through this version drops the leftover values.
	decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/cf", map[string]any{"headers": map[string]any{"X-Title": "app"}}))
	it, _ = e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "cf")
	if strings.Contains(strings.ToLower(it.SecretHeaders), "cf-aig-authorization") {
		t.Fatalf("secret headers %q still hold the dropped header", it.SecretHeaders)
	}
	if _, headers := runtimeHeaders(t, e, e.box, "cf"); !maps.Equal(headers, map[string]string{"X-Title": "app"}) {
		t.Fatalf("headers %v", headers)
	}
}

// An older version's secrets rotate seals the key again and leaves the body and secret_headers
// alone. Once the old key is gone the header values open with no key. That provider must be
// marked unusable with an error that names the way out, the rest of the config must load, and
// the way out must work.
func TestProviderHeadersAfterOlderVersionRotate(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.create(t, "/providers", map[string]any{"name": "cf", "type": "cloudflare", "base_url": "https://gw.example/compat",
		"api_key": "sk-1234567", "headers": map[string]string{"cf-aig-authorization": gatewayToken}})
	e.create(t, "/providers", map[string]any{"name": "other", "type": "openai", "base_url": "https://api.example/v1"})
	newBox, _ := secrets.New(bytes.Repeat([]byte{2}, 32))
	it, err := e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "cf")
	if err != nil {
		t.Fatal(err)
	}
	if it.Secret, _, err = newBox.WithPrevious(e.box).Reseal(it.Secret, secretContext("cf")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.UpdateConfigItem(ctx, it, it.Version); err != nil {
		t.Fatal(err)
	}

	rc, err := Runtime(ctx, e.db, newBox, e.file)
	if err != nil {
		t.Fatalf("Runtime = %v; want the config to load without the provider whose headers do not open", err)
	}
	for _, p := range rc.Providers {
		switch p.Name {
		case "cf":
			if err := p.Unusable; !errors.Is(err, secrets.ErrWrongKey) || !strings.Contains(err.Error(), `provider "cf" header "cf-aig-authorization"`) ||
				!strings.Contains(err.Error(), `"headers": null`) || len(p.Headers) != 0 || p.APIKey != "" {
				t.Fatalf("cf: unusable %v, key %q, headers %v; want a wrong key error naming the header and how to drop it, and nothing opened", err, p.APIKey, p.Headers)
			}
		case "other":
			if p.Unusable != nil {
				t.Fatalf("other: %v", p.Unusable)
			}
		}
	}
	decodeBody(t, e.with(e.db, nil, newBox).do(auth.RoleAdmin, http.MethodPatch, "/providers/cf", map[string]any{"headers": nil}))
	if key, headers := runtimeHeaders(t, e, newBox, "cf"); key != "sk-1234567" || len(headers) != 0 {
		t.Fatalf("after headers: null, key %q headers %v", key, headers)
	}
	if rc, _ := Runtime(ctx, e.db, newBox, e.file); rc.Providers[0].Unusable != nil {
		t.Fatalf("still unusable after headers: null: %v", rc.Providers[0].Unusable)
	}
}

// A replica with the wrong secrets_key must not start: only a header lost while the same
// provider's key still opens, as after an older version's rotate, makes just that provider
// unusable.
func TestProviderHeadersWrongKeyFailsTheLoad(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.create(t, "/providers", map[string]any{"name": "proxy", "type": "vllm", "base_url": "https://proxy.example/v1",
		"headers": map[string]string{"X-Proxy-Key": "proxy-secret-5555"}})
	other, _ := secrets.New(bytes.Repeat([]byte{7}, 32))
	if _, err := Runtime(ctx, e.db, other, e.file); !errors.Is(err, secrets.ErrWrongKey) || !strings.Contains(err.Error(), `provider "proxy" header "X-Proxy-Key"`) {
		t.Fatalf("Runtime with an unrelated key and a header-only provider = %v; want the load to fail naming the header", err)
	}
	// The same check refuses a write on that replica, so it cannot seal values under its key.
	wrong := e.with(e.db, nil, other)
	wantError(t, wrong.do(auth.RoleAdmin, http.MethodPost, "/providers", map[string]any{"name": "more", "type": "vllm", "base_url": "https://more.example/v1",
		"headers": map[string]string{"X-More": "more-secret-1234"}}), http.StatusBadRequest, "invalid_config", "")
	if _, err := e.db.ConfigItem(ctx, store.DefaultOrg, "providers", "more"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the refused write was stored: %v", err)
	}
	e.create(t, "/providers", map[string]any{"name": "cf", "type": "cloudflare", "base_url": "https://gw.example/compat",
		"api_key": "sk-1234567", "headers": map[string]string{"cf-aig-authorization": gatewayToken}})
	if err := e.db.DeleteConfigItem(ctx, store.DefaultOrg, "providers", "proxy", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Runtime(ctx, e.db, other, e.file); !errors.Is(err, secrets.ErrWrongKey) || !strings.Contains(err.Error(), `provider "cf" api_key`) {
		t.Fatalf("Runtime with an unrelated key = %v; want the load to fail on the api_key", err)
	}
}

// The last four characters of a short header value are most of it, and the body goes to
// viewers and into every audit diff.
func TestHeaderLast4(t *testing.T) {
	got := headerLast4(map[string]string{"short": "abcd1234", "eleven": "abcdefg1234", "twelve": "abcdefgh1234", "token": gatewayToken})
	want := map[string]string{"short": "", "eleven": "", "twelve": "1234", "token": "9876"}
	if !maps.Equal(got, want) {
		t.Fatalf("headerLast4 = %v; want %v", got, want)
	}
	e := newEnv(t)
	body := e.create(t, "/providers", map[string]any{"name": "proxy", "type": "vllm", "base_url": "https://proxy.example/v1",
		"headers": map[string]string{"X-Proxy-Key": "k8chars1"}})
	if h := body["headers"].(map[string]any)["X-Proxy-Key"].(map[string]any); h["set"] != true || h["last4"] != nil {
		t.Fatalf("short header shown as %v", h)
	}
	if _, headers := runtimeHeaders(t, e, e.box, "proxy"); headers["X-Proxy-Key"] != "k8chars1" {
		t.Fatalf("short header not sent: %v", headers)
	}
}

// An api_key shows its last four characters by the same rule as a header value (issue #304).
func TestProviderKeyLast4(t *testing.T) {
	for _, tc := range []struct {
		name, key, last4 string
	}{
		{"five", "ab123", ""},
		{"eight", "abcd1234", ""},
		{"eleven", "abcdefg1234", ""},
		{"twelve", "abcdefgh1234", "1234"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			created := e.create(t, "/providers", map[string]any{"name": "p", "type": "openai", "api_key": tc.key})
			read := decodeBody(t, e.do(auth.RoleAdmin, http.MethodGet, "/providers/p", nil))
			for when, body := range map[string]map[string]any{"write": created, "read": read} {
				k := body["api_key"].(map[string]any)
				got, _ := k["last4"].(string)
				if k["set"] != true || got != tc.last4 {
					t.Fatalf("%s: api_key %v; want set and last4 %q", when, k, tc.last4)
				}
			}
		})
	}
}

func TestProviderHeadersRefused(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		name    string
		headers any
		want    string
	}{
		{"set by transponder", map[string]any{"Authorization": "Bearer x"}, `header \"Authorization\" is set by transponder`},
		{"not a token", map[string]any{"X Title": "app"}, `header \"X Title\" is not a valid header name`},
		{"newline", map[string]any{"X-Title": "a\nInjected: b"}, "may not hold a line break"},
		{"same name twice", map[string]any{"X-A": "1", "x-a": "2"}, "is given twice"},
		{"a number", map[string]any{"X-A": 1}, "headers"},
		{"a list", []string{"X-A"}, "headers"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := e.do(auth.RoleAdmin, http.MethodPost, "/providers", map[string]any{"name": "p", "type": "openai", "headers": tt.headers})
			wantError(t, rec, http.StatusBadRequest, "invalid", "headers")
			if !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("body %s does not say %q", rec.Body, tt.want)
			}
		})
	}
	e.create(t, "/providers", map[string]any{"name": "p", "type": "openai", "headers": map[string]string{"X-Title": "app"}})
	for _, patch := range []map[string]any{
		{"headers": map[string]any{"Authorization": "x"}},
		{"headers": map[string]any{"X-B": 5}},
		{"headers": "X-B"},
		// A change of case must not leave two of one header.
		{"headers": map[string]any{"x-title": "a", "X-TITLE": "b"}},
	} {
		wantError(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/p", patch), http.StatusBadRequest, "invalid", "headers")
	}
}

func TestProviderHeadersWithoutSecretsKey(t *testing.T) {
	e := newEnv(t).with(nil, nil, nil)
	e = e.with(e.db, nil, nil)
	wantError(t, e.do(auth.RoleAdmin, http.MethodPost, "/providers", map[string]any{"name": "o", "type": "openai", "headers": map[string]string{"X-A": "1"}}),
		http.StatusBadRequest, "secrets_key_missing", "headers")
}

func TestFileProviderHeaders(t *testing.T) {
	e := newEnv(t)
	cfg := fileConfig()
	cfg.Providers[0].Headers = map[string]string{"cf-aig-authorization": "Bearer from-file-4321"}
	e = e.with(e.db, cfg, e.box)
	e.sync(t, cfg)
	it, err := e.db.ConfigItem(context.Background(), store.DefaultOrg, "providers", "oa")
	if err != nil || strings.Contains(it.Secret+string(it.Body), "from-file") || it.Secret != "" || it.SecretHeaders != "" {
		t.Fatalf("stored %+v, %v", it, err)
	}
	if _, headers := runtimeHeaders(t, e, e.box, "oa"); headers["cf-aig-authorization"] != "Bearer from-file-4321" {
		t.Fatalf("headers %v", headers)
	}
	p := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/providers/oa", nil))
	if h := p["headers"].(map[string]any)["cf-aig-authorization"].(map[string]any); h["last4"] != "4321" {
		t.Fatalf("provider %v", p)
	}
	// A changed value in the file reaches the runtime config without a store write.
	cfg.Providers[0].Headers["cf-aig-authorization"] = "Bearer rotated-0000"
	if _, headers := runtimeHeaders(t, e, e.box, "oa"); headers["cf-aig-authorization"] != "Bearer rotated-0000" {
		t.Fatalf("headers %v", headers)
	}
}

func TestResealHeaders(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.create(t, "/providers", map[string]any{"name": "cf", "type": "cloudflare", "base_url": "https://gw.example/compat",
		"api_key": "sk-1234567", "headers": map[string]string{"cf-aig-authorization": gatewayToken}})
	e.create(t, "/providers", map[string]any{"name": "proxy", "type": "vllm", "base_url": "https://proxy.example/v1",
		"headers": map[string]string{"X-Proxy-Key": "proxy-secret-5555"}})
	newBox, _ := secrets.New(bytes.Repeat([]byte{2}, 32))
	both := newBox.WithPrevious(e.box)
	n, err := Reseal(ctx, e.db, both, func() time.Time { return testNow })
	if err != nil || n != 2 {
		t.Fatalf("Reseal = %d, %v; want 2", n, err)
	}
	key, headers := runtimeHeaders(t, e, newBox, "cf")
	if key != "sk-1234567" || headers["cf-aig-authorization"] != gatewayToken {
		t.Fatalf("cf after reseal: key %q headers %v", key, headers)
	}
	if _, headers = runtimeHeaders(t, e, newBox, "proxy"); headers["X-Proxy-Key"] != "proxy-secret-5555" {
		t.Fatalf("proxy after reseal: headers %v", headers)
	}
	recs, _ := e.db.ListAudit(ctx, store.AuditQuery{OrgID: store.DefaultOrg, Actor: ActorCLI, Limit: 10})
	for _, r := range recs {
		if strings.Contains(string(r.Diff), "secret") {
			t.Fatalf("audit %s", r.Diff)
		}
	}
	if n, err := Reseal(ctx, e.db, both, time.Now); err != nil || n != 0 {
		t.Fatalf("second Reseal = %d, %v", n, err)
	}
	// A header value that opens with no key stops the rotation, naming the header.
	if rec := e.with(e.db, nil, newBox).do(auth.RoleAdmin, http.MethodDelete, "/providers/cf", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d %s", rec.Code, rec.Body)
	}
	third, _ := secrets.New(bytes.Repeat([]byte{3}, 32))
	if _, err := Reseal(ctx, e.db, third, time.Now); !errors.Is(err, secrets.ErrWrongKey) || !strings.Contains(err.Error(), `provider "proxy" header "X-Proxy-Key"`) ||
		!strings.Contains(err.Error(), `"headers": null`) {
		t.Fatalf("Reseal with an unrelated key: %v; want the header named and how to drop it", err)
	}
}
