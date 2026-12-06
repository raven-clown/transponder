package admin

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
)

// runtimeAttemptTimeout returns the attempt timeout the loaded config gives provider name.
func runtimeAttemptTimeout(t *testing.T, e *env, name string) *time.Duration {
	t.Helper()
	rc, err := Runtime(context.Background(), e.db, e.box, e.file)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range rc.Providers {
		if p.Name == name {
			return p.AttemptTimeout
		}
	}
	t.Fatalf("no provider %q in %+v", name, rc.Providers)
	return nil
}

func TestProviderAttemptTimeout(t *testing.T) {
	e := newEnv(t)
	body := e.create(t, "/providers", map[string]any{"name": "ollama", "type": "ollama", "base_url": "http://gpu1:11434", "attempt_timeout": "180s"})
	if body["attempt_timeout"] != "3m0s" {
		t.Fatalf("created %v", body)
	}
	if got := runtimeAttemptTimeout(t, e, "ollama"); got == nil || *got != 3*time.Minute {
		t.Fatalf("runtime attempt_timeout %v", got)
	}
	if get := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/providers/ollama", nil)); get["attempt_timeout"] != "3m0s" {
		t.Fatalf("get %v", get)
	}

	// A patch that leaves it out keeps it.
	body = decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/ollama", map[string]any{"base_url": "http://gpu2:11434"}))
	if body["attempt_timeout"] != "3m0s" {
		t.Fatalf("after another field changed %v", body)
	}
	body = decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/ollama", map[string]any{"attempt_timeout": "90s"}))
	if body["attempt_timeout"] != "1m30s" {
		t.Fatalf("patched %v", body)
	}
	if got := runtimeAttemptTimeout(t, e, "ollama"); got == nil || *got != 90*time.Second {
		t.Fatalf("runtime attempt_timeout %v", got)
	}

	// null goes back to settings.attempt_timeout.
	body = decodeBody(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/ollama", map[string]any{"attempt_timeout": nil}))
	if _, ok := body["attempt_timeout"]; ok {
		t.Fatalf("after null %v", body)
	}
	if got := runtimeAttemptTimeout(t, e, "ollama"); got != nil {
		t.Fatalf("runtime attempt_timeout %s, want unset", *got)
	}
	if body := e.create(t, "/providers", map[string]any{"name": "cloud", "type": "openai"}); body["attempt_timeout"] != nil {
		t.Fatalf("a provider without one %v", body)
	}
}

func TestProviderAttemptTimeoutRefused(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		name  string
		value any
		want  string
	}{
		{"zero", "0s", "attempt_timeout must be a duration above 0s"},
		{"negative", "-5s", "attempt_timeout must be a duration above 0s"},
		{"not a duration", "soon", "attempt_timeout must be a duration above 0s"},
		{"a number", 30, "attempt_timeout must be a duration above 0s"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := e.do(auth.RoleAdmin, http.MethodPost, "/providers", map[string]any{"name": "p", "type": "openai", "attempt_timeout": tt.value})
			wantError(t, rec, http.StatusBadRequest, "invalid", "attempt_timeout")
			if !strings.Contains(rec.Body.String(), tt.want) {
				t.Fatalf("body %s does not say %q", rec.Body, tt.want)
			}
		})
	}
	e.create(t, "/providers", map[string]any{"name": "p", "type": "openai"})
	for _, v := range []any{"0s", "-1m", "soon", 30} {
		wantError(t, e.do(auth.RoleAdmin, http.MethodPatch, "/providers/p", map[string]any{"attempt_timeout": v}), http.StatusBadRequest, "invalid", "attempt_timeout")
	}
}

func TestFileProviderAttemptTimeout(t *testing.T) {
	e := newEnv(t)
	cfg := fileConfig()
	d := 2 * time.Minute
	cfg.Providers[0].AttemptTimeout = &d
	e = e.with(e.db, cfg, e.box)
	e.sync(t, cfg)
	if got := runtimeAttemptTimeout(t, e, "oa"); got == nil || *got != d {
		t.Fatalf("runtime attempt_timeout %v", got)
	}
	if p := decodeBody(t, e.do(auth.RoleViewer, http.MethodGet, "/providers/oa", nil)); p["attempt_timeout"] != "2m0s" {
		t.Fatalf("provider %v", p)
	}
}
