package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/api"
	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/provider/echo"
	"github.com/raven-clown/transponder/internal/router"
	"github.com/raven-clown/transponder/internal/runtime"
	"github.com/raven-clown/transponder/internal/store"
)

func TestRoles(t *testing.T) {
	e := newEnv(t)
	tests := []struct {
		name   string
		role   auth.Role
		method string
		path   string
		body   any
		want   int
		code   string
	}{
		{"no key", "", http.MethodGet, "/keys", nil, http.StatusUnauthorized, "unauthenticated"},
		{"member reads", auth.RoleMember, http.MethodGet, "/keys", nil, http.StatusForbidden, "forbidden"},
		{"viewer reads", auth.RoleViewer, http.MethodGet, "/keys", nil, http.StatusOK, ""},
		{"viewer writes", auth.RoleViewer, http.MethodPost, "/keys", map[string]any{"name": "x"}, http.StatusForbidden, "forbidden"},
		{"viewer deletes", auth.RoleViewer, http.MethodDelete, "/keys/the-member", nil, http.StatusForbidden, "forbidden"},
		{"admin writes", auth.RoleAdmin, http.MethodPost, "/keys", map[string]any{"name": "x"}, http.StatusCreated, ""},
		{"member status", auth.RoleMember, http.MethodGet, "/status", nil, http.StatusForbidden, "forbidden"},
		{"viewer audit", auth.RoleViewer, http.MethodGet, "/audit", nil, http.StatusOK, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := e.do(tt.role, tt.method, tt.path, tt.body)
			if tt.code != "" {
				wantError(t, rec, tt.want, tt.code, "")
				return
			}
			if rec.Code != tt.want {
				t.Fatalf("status %d, want %d; body %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}

func TestUnknownEndpoint(t *testing.T) {
	e := newEnv(t)
	rec := e.raw(auth.RoleAdmin, http.MethodGet, "/nothing", nil)
	wantError(t, rec, http.StatusNotFound, "not_found", "")
}

func TestServesOpenAPI(t *testing.T) {
	e := newEnv(t)
	rec := e.do(auth.RoleViewer, http.MethodGet, "/openapi.yaml", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != string(api.OpenAPI) || rec.Header().Get("Content-Type") != "application/yaml" {
		t.Fatalf("status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestStatus(t *testing.T) {
	e := newEnv(t)
	body := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))
	if body["version"] != "test" || body["uptime_seconds"] != float64(90) {
		t.Fatalf("status %v", body)
	}
	st := body["store"].(map[string]any)
	if st["kind"] != "sqlite" || st["healthy"] != true {
		t.Fatalf("store %v", st)
	}
	cfg := body["config"].(map[string]any)
	if cfg["version"] != float64(1) || cfg["reload_failed"] != false || cfg["failed_at"] != nil {
		t.Fatalf("config %v", cfg)
	}
	// Without a router there is nothing to list, and the field is still there.
	if cd, ok := body["cooldowns"].([]any); !ok || len(cd) != 0 {
		t.Fatalf("cooldowns %v", body["cooldowns"])
	}

	e.reload.status = runtime.Status{Version: 3, LoadedAt: testNow, Failed: true, FailedVersion: 4, Error: "route x uses provider y", FailedAt: testNow}
	cfg = decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["config"].(map[string]any)
	if cfg["reload_failed"] != true || cfg["failed_version"] != float64(4) || cfg["error"] != "route x uses provider y" || cfg["failed_at"] == nil {
		t.Fatalf("config %v", cfg)
	}
}

func TestStatusCooldowns(t *testing.T) {
	e := newEnv(t)
	prov := echo.New("ollama")
	rt := router.New([]router.Route{{Match: "gpt-*", Targets: []router.Target{{Provider: prov, Type: "echo"}}}})
	rt.SetCooldown(2, time.Minute, func() time.Time { return testNow })
	e.router = rt

	target, err := rt.Resolve("gpt-4o")
	if err != nil {
		t.Fatal(err)
	}
	rt.Report(target, false)
	if cd := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["cooldowns"].([]any); len(cd) != 0 {
		t.Fatalf("cooldowns before the target cools: %v", cd)
	}
	rt.Report(target, false)

	cd := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["cooldowns"].([]any)
	if len(cd) != 1 {
		t.Fatalf("cooldowns %v", cd)
	}
	c := cd[0].(map[string]any)
	want := map[string]any{"route": "gpt-*", "provider": "ollama", "model": "gpt-4o", "failures": float64(2), "until": testNow.Add(time.Minute).Format(time.RFC3339Nano)}
	for k, v := range want {
		if c[k] != v {
			t.Fatalf("cooldown %s = %v, want %v", k, c[k], v)
		}
	}

	rt.Report(target, true)
	if cd := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["cooldowns"].([]any); len(cd) != 0 {
		t.Fatalf("cooldowns after a success: %v", cd)
	}
}

func TestStatusUpstreams(t *testing.T) {
	e := newEnv(t)
	if up := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["upstreams"].([]any); len(up) != 0 {
		t.Fatalf("upstreams without a router: %v", up)
	}
	rt := router.New([]router.Route{{Match: "m", Targets: []router.Target{{Provider: echo.New("gpu1"), Type: "echo"}}}})
	e.router = rt
	target, err := rt.Resolve("m")
	if err != nil {
		t.Fatal(err)
	}
	end := rt.Begin(target)
	up := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["upstreams"].([]any)
	if len(up) != 1 || !reflect.DeepEqual(up[0], map[string]any{"provider": "gpu1", "model": "m", "in_flight": float64(1)}) {
		t.Fatalf("upstreams %v", up)
	}
	end()
	if up := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["upstreams"].([]any); len(up) != 0 {
		t.Fatalf("upstreams after the call: %v", up)
	}
}

// resolve lists a model's targets in the order the router would try them now.
func TestResolveTierOrder(t *testing.T) {
	e := newEnv(t)
	gpu1, gpu2, cloud := echo.New("gpu1"), echo.New("gpu2"), echo.New("cloud")
	rt := router.New([]router.Route{{Match: "qwen3-32b", Targets: []router.Target{
		{Provider: cloud, Type: "echo", Model: "gpt-5-mini", Tier: 2},
		{Provider: gpu1, Type: "echo", Tier: 1, Weight: 2},
		{Provider: gpu2, Type: "echo", Tier: 1},
	}}})
	rt.SetRand(func(int) int { return 0 })
	e.router = rt
	busy, err := rt.Plan("qwen3-32b")
	if err != nil {
		t.Fatal(err)
	}
	// Two calls on gpu1 score 3/2 against gpu2's 1, so gpu2 goes first.
	defer rt.Begin(busy.Targets[0])()
	defer rt.Begin(busy.Targets[0])()

	body := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/routes/resolve?model=qwen3-32b", nil))
	want := map[string]any{"route": "qwen3-32b", "targets": []any{
		map[string]any{"provider": "gpu2", "model": "qwen3-32b", "tier": float64(1), "weight": float64(1)},
		map[string]any{"provider": "gpu1", "model": "qwen3-32b", "tier": float64(1), "weight": float64(2)},
		map[string]any{"provider": "cloud", "model": "gpt-5-mini", "tier": float64(2), "weight": float64(1)},
	}}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("resolve = %v\nwant %v", body, want)
	}
	wantError(t, e.do(auth.RoleViewer, http.MethodGet, "/routes/resolve?model=other", nil), http.StatusNotFound, "no_route", "model")
	wantError(t, e.do(auth.RoleViewer, http.MethodGet, "/routes/resolve", nil), http.StatusBadRequest, "invalid", "model")
}

// A route written through the API keeps its tiers and weights, and one with tiers on only
// some targets is refused as a config that would not load.
func TestRouteTiersThroughAPI(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"gpu1", "gpu2"} {
		if rec := e.do(auth.RoleAdmin, http.MethodPost, "/providers", map[string]any{"name": name, "type": "echo"}); rec.Code != http.StatusCreated {
			t.Fatalf("provider: %d %s", rec.Code, rec.Body)
		}
	}
	rec := e.do(auth.RoleAdmin, http.MethodPost, "/routes", map[string]any{"match": "m", "targets": []any{
		map[string]any{"provider": "gpu1", "tier": 1, "weight": 2},
		map[string]any{"provider": "gpu2", "tier": 2},
	}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	targets := decodeBody(t, rec)["targets"].([]any)
	if !reflect.DeepEqual(targets[0], map[string]any{"provider": "gpu1", "tier": float64(1), "weight": float64(2)}) {
		t.Fatalf("targets %v", targets)
	}
	rc, err := Runtime(e.t.Context(), e.db, e.box, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := rc.Routes[0].Targets; got[0].TierOrZero() != 1 || got[0].WeightOrZero() != 2 || got[1].TierOrZero() != 2 {
		t.Fatalf("runtime targets %+v", got)
	}
	for _, targets := range [][]any{
		{map[string]any{"provider": "gpu1", "tier": 1}, map[string]any{"provider": "gpu2"}},
		{map[string]any{"provider": "gpu1", "weight": 0}},
		{map[string]any{"provider": "gpu1", "tier": 0}, map[string]any{"provider": "gpu2", "tier": 0}},
	} {
		wantError(t, e.do(auth.RoleAdmin, http.MethodPost, "/routes", map[string]any{"match": "bad", "targets": targets}), http.StatusBadRequest, "invalid_config", "")
	}
}

func TestRouteConcurrencyThroughAPI(t *testing.T) {
	e := newEnv(t)
	if rec := e.do(auth.RoleAdmin, http.MethodPost, "/providers", map[string]any{"name": "gpu1", "type": "echo"}); rec.Code != http.StatusCreated {
		t.Fatalf("provider: %d %s", rec.Code, rec.Body)
	}
	rec := e.do(auth.RoleAdmin, http.MethodPost, "/routes", map[string]any{"match": "m", "queue_timeout": "20000ms", "targets": []any{
		map[string]any{"provider": "gpu1", "max_concurrency": 16},
	}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	body := decodeBody(t, rec)
	if body["queue_timeout"] != "20s" || !reflect.DeepEqual(body["targets"], []any{map[string]any{"provider": "gpu1", "max_concurrency": float64(16)}}) {
		t.Fatalf("route %v", body)
	}
	rc, err := Runtime(e.t.Context(), e.db, e.box, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := rc.Routes[0]; r.QueueTimeout != 20*time.Second || r.Targets[0].MaxConcurrency != 16 {
		t.Fatalf("runtime route %+v", r)
	}
	id := body["id"].(string)
	wantError(t, e.do(auth.RoleAdmin, http.MethodPatch, "/routes/"+id, map[string]any{"queue_timeout": "soon"}), http.StatusBadRequest, "invalid", "queue_timeout")
	wantError(t, e.do(auth.RoleAdmin, http.MethodPost, "/routes", map[string]any{"match": "neg", "targets": []any{
		map[string]any{"provider": "gpu1", "max_concurrency": -1},
	}}), http.StatusBadRequest, "invalid_config", "")
	t.Run("set and clear max_queued", func(t *testing.T) {
		rec := e.do(auth.RoleAdmin, http.MethodPatch, "/routes/"+id, map[string]any{"max_queued": 200})
		if rec.Code != http.StatusOK || decodeBody(t, rec)["max_queued"] != float64(200) {
			t.Fatalf("set max_queued: %d %s", rec.Code, rec.Body)
		}
		rec = e.do(auth.RoleAdmin, http.MethodPatch, "/routes/"+id, map[string]any{"max_queued": 0})
		if rec.Code != http.StatusOK {
			t.Fatalf("clear max_queued: %d %s", rec.Code, rec.Body)
		}
		if v, ok := decodeBody(t, rec)["max_queued"]; ok && v != float64(0) {
			t.Fatalf("max_queued after reset: %v", v)
		}
	})
	t.Run("negative max_queued on create", func(t *testing.T) {
		rec := e.do(auth.RoleAdmin, http.MethodPost, "/routes", map[string]any{
			"match": "negative-queue", "max_queued": -1,
			"targets": []any{map[string]any{"provider": "gpu1"}},
		})
		wantError(t, rec, http.StatusBadRequest, "invalid", "max_queued")
	})
	t.Run("negative max_queued on patch", func(t *testing.T) {
		rec := e.do(auth.RoleAdmin, http.MethodPatch, "/routes/"+id, map[string]any{"max_queued": -1})
		wantError(t, rec, http.StatusBadRequest, "invalid", "max_queued")
	})
}

func TestStatusQueue(t *testing.T) {
	e := newEnv(t)
	rt := router.New([]router.Route{{Match: "m", Targets: []router.Target{{Provider: echo.New("gpu1"), Type: "echo", MaxConcurrency: 1}}}})
	e.router = rt
	target, err := rt.Resolve("m")
	if err != nil {
		t.Fatal(err)
	}
	release, ok, err := rt.Take(t.Context(), target)
	if !ok || err != nil {
		t.Fatalf("Take = %v, %v", ok, err)
	}
	defer release()
	up := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["upstreams"].([]any)
	if len(up) != 1 || !reflect.DeepEqual(up[0], map[string]any{"provider": "gpu1", "model": "m", "in_flight": float64(0), "max_concurrency": float64(1), "queued": float64(0)}) {
		t.Fatalf("upstreams %v", up)
	}
}

func TestStatusStoreDown(t *testing.T) {
	base := newEnv(t)
	e := base.on(failing{Store: base.db, err: errStore})
	st := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/status", nil))["store"].(map[string]any)
	if st["healthy"] != false || st["error"] != "store down" {
		t.Fatalf("store %v", st)
	}
}

func TestStoreErrors(t *testing.T) {
	base := newEnv(t)
	e := base.on(failing{Store: base.db, err: errStore})
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/keys"},
		{http.MethodGet, "/keys/x"},
		{http.MethodPost, "/keys"},
		{http.MethodPatch, "/keys/x"},
		{http.MethodDelete, "/keys/x"},
		{http.MethodPost, "/keys/x/rotate"},
		{http.MethodGet, "/usage"},
		{http.MethodGet, "/requests"},
		{http.MethodGet, "/audit"},
	} {
		var body any
		switch tc.method {
		case http.MethodPost:
			body = map[string]any{"name": "x"}
		case http.MethodPatch:
			body = map[string]any{}
		}
		if strings.HasSuffix(tc.path, "/rotate") {
			body = nil
		}
		rec := e.raw(auth.RoleAdmin, tc.method, tc.path, body)
		wantError(t, rec, http.StatusInternalServerError, "internal", "")
	}
	if !strings.Contains(e.logs.String(), "store down") {
		t.Fatalf("the error was not logged: %s", e.logs)
	}
}

func TestDenyErrors(t *testing.T) {
	e := newEnv(t)
	h := &handler{d: Deps{Logger: e.handlerLogger()}}
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{auth.ErrUnavailable, http.StatusServiceUnavailable, "auth_unavailable"},
		{fmt.Errorf("%w: disk I/O error", auth.ErrStoreUnavailable), http.StatusServiceUnavailable, "store_unavailable"},
		{errors.New("lookup failed"), http.StatusInternalServerError, "internal"},
	}
	for _, tt := range tests {
		rec := e.recorder()
		h.deny(rec, e.request(), tt.err)
		wantError(t, rec, tt.status, tt.code, "")
	}
}

func TestStoreDownWhileAuthenticating(t *testing.T) {
	e := newEnv(t)
	var logs bytes.Buffer
	e.h = New(Deps{
		Auth:   auth.NewAuthenticator(e.db, e.now),
		Store:  e.db,
		Reload: e.reload,
		Logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:    e.now,
	})
	if err := e.db.Close(); err != nil {
		t.Fatal(err)
	}
	// Every operation in openapi.yaml checks the caller, so every one must list the 503; do
	// validates each answer against the file.
	e.spec = loadSpec(t)
	params := regexp.MustCompile(`\{[^}]+\}`)
	ops := e.spec.operations()
	if len(ops) == 0 {
		t.Fatal("no operations in openapi.yaml")
	}
	for _, op := range ops {
		method, tmpl, _ := strings.Cut(op, " ")
		path := params.ReplaceAllString(tmpl, "x")
		rec := e.do(auth.RoleAdmin, method, path, nil)
		wantError(t, rec, http.StatusServiceUnavailable, "store_unavailable", "")
		if rec.Header().Get("Retry-After") != "5" {
			t.Fatalf("%s: headers %v", op, rec.Header())
		}
	}
	if strings.Contains(logs.String(), `"level":"ERROR"`) || !strings.Contains(logs.String(), `"level":"WARN"`) {
		t.Fatalf("logs:\n%s", logs.String())
	}

	// A caller who left during the lookup is not a store problem.
	logs.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, Prefix+"/status", nil)
	req.Header.Set("Authorization", "Bearer "+e.keys[auth.RoleAdmin])
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if strings.Contains(logs.String(), `"level":"ERROR"`) || strings.Contains(logs.String(), `"level":"WARN"`) || !strings.Contains(logs.String(), "caller left") {
		t.Fatalf("logs:\n%s", logs.String())
	}
	// 499 like a gateway caller who left, so request metrics do not count an outage.
	if rec.Code != statusCallerGone {
		t.Fatalf("status %d, want %d", rec.Code, statusCallerGone)
	}
}

func TestIfMatch(t *testing.T) {
	tests := []struct {
		header string
		want   int64
		ok     bool
	}{
		{"", 0, true},
		{`"3"`, 3, true},
		{`W/"7"`, 7, true},
		{"12", 12, true},
		{`"0"`, 0, false},
		{`"abc"`, 0, false},
		{"*", 0, false},
	}
	e := newEnv(t)
	for _, tt := range tests {
		r := e.request()
		r.Header.Set("If-Match", tt.header)
		got, err := ifMatch(r)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("If-Match %q: %d, %v", tt.header, got, err)
		}
	}
}

func TestReadPage(t *testing.T) {
	e := newEnv(t)
	for _, q := range []string{"limit=0", "limit=501", "limit=x"} {
		wantError(t, e.do(auth.RoleViewer, http.MethodGet, "/keys?"+q, nil), http.StatusBadRequest, "invalid", "limit")
	}
	for _, q := range []string{"cursor=***", "cursor="} {
		rec := e.do(auth.RoleViewer, http.MethodGet, "/audit?"+q, nil)
		if q == "cursor=" {
			if rec.Code != http.StatusOK {
				t.Fatalf("empty cursor: %d", rec.Code)
			}
			continue
		}
		wantError(t, rec, http.StatusBadRequest, "invalid", "cursor")
	}
}

func TestWriteLogsFailedReload(t *testing.T) {
	e := newEnv(t)
	e.reload.err = errors.New("bad config")
	rec := e.do(auth.RoleAdmin, http.MethodPost, "/keys", map[string]any{"name": "still-made"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d; body %s", rec.Code, rec.Body)
	}
	if !strings.Contains(e.logs.String(), "bad config") {
		t.Fatalf("the failed reload was not logged: %s", e.logs)
	}
	if _, err := e.db.KeyByName(context.Background(), store.DefaultOrg, "still-made"); err != nil {
		t.Fatal(err)
	}
}

func TestNoReloader(t *testing.T) {
	e := newEnv(t)
	h := New(Deps{Auth: auth.NewAuthenticator(e.db, e.now), Store: e.db, Logger: e.handlerLogger(), Now: e.now})
	r := e.request()
	r.Method = http.MethodGet
	r.URL.Path = Prefix + "/status"
	r.Header.Set("Authorization", "Bearer "+e.keys[auth.RoleAdmin])
	rec := e.recorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
}
