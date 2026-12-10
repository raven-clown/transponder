package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/config"
	"github.com/raven-clown/transponder/internal/store"
	"github.com/raven-clown/transponder/internal/store/postgres/pgtest"
	"github.com/raven-clown/transponder/internal/store/sqlite"
)

func TestKeysCreate(t *testing.T) {
	tests := map[string]func(t *testing.T) string{
		"sqlite": func(t *testing.T) string {
			// The gateway made the database on its first start.
			path := filepath.Join(t.TempDir(), "transponder.db")
			db, err := sqlite.Open(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			return fmt.Sprintf("store:\n  sqlite: %q\n", path)
		},
		"postgres": func(t *testing.T) string {
			return fmt.Sprintf("store:\n  postgres: %q\n", pgtest.DSN(t))
		},
	}
	for name, storeYAML := range tests {
		t.Run(name, func(t *testing.T) {
			testKeysCreate(t, storeYAML(t))
		})
	}
}

func testKeysCreate(t *testing.T, storeYAML string) {
	ctx := context.Background()
	cfgPath := filepath.Join(t.TempDir(), "transponder.yaml")
	if err := os.WriteFile(cfgPath, []byte(storeYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	create := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"keys", "create", "--config", cfgPath}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	code, out, errOut := create("--name", "ops", "--role", "admin", "--team", "platform", "--team", "ml")
	if code != 0 || errOut != "" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
	secret := strings.TrimSuffix(out, "\n")
	if !strings.HasPrefix(secret, "tp_") || strings.ContainsAny(secret, " \n") {
		t.Fatalf("stdout must be the secret alone, got %q", out)
	}

	cfg, err := config.Load(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(ctx, cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/admin/v1/keys", nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	id, err := auth.NewAuthenticator(db, time.Now).Authenticate(r)
	if err != nil || id.Key != "ops" || id.Role != auth.RoleAdmin || !slices.Equal(id.Teams, []string{"platform", "ml"}) {
		t.Fatalf("identity %+v, %v", id, err)
	}
	recs, err := db.ListAudit(ctx, store.AuditQuery{OrgID: store.DefaultOrg, Limit: 10})
	if err != nil || len(recs) != 1 {
		t.Fatalf("audit %+v, %v", recs, err)
	}
	a := recs[0]
	if a.Actor != "cli" || a.Action != "create" || a.Kind != "keys" || a.Resource != "ops" {
		t.Fatalf("audit %+v", a)
	}
	var diff struct{ Before, After map[string]any }
	if err := json.Unmarshal(a.Diff, &diff); err != nil || diff.Before != nil || diff.After["role"] != "admin" || diff.After["source"] != "api" {
		t.Fatalf("diff %s, %v", a.Diff, err)
	}
	if strings.Contains(string(a.Diff), secret) {
		t.Fatalf("the audit diff carries the secret: %s", a.Diff)
	}

	refused := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"name in use", []string{"--name", "ops"}, 1, `a key named "ops" already exists`},
		{"no name", nil, 1, `--name ""`},
		{"bad name", []string{"--name", "two words"}, 1, `--name "two words"`},
		{"bad role", []string{"--name", "x", "--role", "owner"}, 1, `--role "owner"`},
		{"empty role", []string{"--name", "x", "--role", ""}, 1, `--role ""`},
		{"empty team", []string{"--name", "x", "--team", ""}, 2, "a team name must not be empty"},
		{"unknown flag", []string{"--name", "x", "--owner", "me"}, 2, "flag provided but not defined"},
		{"extra argument", []string{"--name", "x", "now"}, 2, `unexpected argument "now"`},
	}
	for _, tt := range refused {
		code, out, errOut := create(tt.args...)
		if code != tt.code || out != "" || !strings.Contains(errOut, tt.want) {
			t.Errorf("%s: code %d, stdout %q, stderr %q; want %d and %q", tt.name, code, out, errOut, tt.code, tt.want)
		}
	}
	keys, err := db.ListKeys(ctx, store.DefaultOrg)
	if err != nil || len(keys) != 1 {
		t.Fatalf("keys %+v, %v; a refused create must write nothing", keys, err)
	}
	if recs, _ := db.ListAudit(ctx, store.AuditQuery{OrgID: store.DefaultOrg, Limit: 10}); len(recs) != 1 {
		t.Fatalf("audit records %d, want 1", len(recs))
	}
}

// TestKeysCreateNeedsTheDatabase checks that a SQLite path the gateway never used is refused:
// a key written to a new, empty database would fail with 401 against the real one.
func TestKeysCreateNeedsTheDatabase(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "elsewhere.db")
	cfgPath := filepath.Join(dir, "transponder.yaml")
	if err := os.WriteFile(cfgPath, fmt.Appendf(nil, "store:\n  sqlite: %q\n", missing), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"keys", "create", "--config", cfgPath, "--name", "admin", "--role", "admin"}, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), missing) || !strings.Contains(stderr.String(), "no SQLite database") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("the database was created: %v", err)
	}
}

func TestKeysUsage(t *testing.T) {
	for _, args := range [][]string{{"keys"}, {"keys", "rotate"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "usage: transponder keys create") {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestBootstrapAdmin(t *testing.T) {
	off, on := false, true
	adminMapping, err := auth.NewOIDC(auth.OIDCConfig{Issuer: "https://idp.example.com", Audience: "transponder",
		RolesClaim: "roles", RoleMapping: map[string]auth.Role{"ops": auth.RoleAdmin}})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		bootstrap *bool
		oidc      *auth.OIDC
		haveAdmin bool
		wantKey   bool
		wantLog   bool
	}{
		{name: "unset", wantKey: true},
		{name: "true", bootstrap: &on, wantKey: true},
		{name: "false", bootstrap: &off, wantLog: true},
		{name: "false with an admin key", bootstrap: &off, haveAdmin: true},
		{name: "true with an admin key", bootstrap: &on, haveAdmin: true},
		{name: "admin mapping", bootstrap: &on, oidc: adminMapping},
		{name: "false and an admin mapping", bootstrap: &off, oidc: adminMapping},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "t.db")
			db, err := sqlite.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if tt.haveAdmin {
				_, hash, last4, _ := auth.NewKey()
				if err := db.CreateKey(ctx, store.APIKey{OrgID: store.DefaultOrg, Name: "ops", Hash: hash, Last4: last4, Role: "admin", CreatedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			var stderr, logs bytes.Buffer
			cfg := &config.Bootstrap{BootstrapAdminKey: tt.bootstrap, Store: config.Store{SQLite: path}}
			// At log_level warn, so a hint below warn would be lost.
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			if err := bootstrapAdmin(ctx, cfg, db, tt.oidc, logger, &stderr); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(stderr.String(), "tp_"); got != tt.wantKey {
				t.Fatalf("key printed = %v, want %v; stderr %q", got, tt.wantKey, stderr.String())
			}
			if got := strings.Contains(logs.String(), "transponder keys create"); got != tt.wantLog {
				t.Fatalf("hint logged = %v, want %v; logs %q", got, tt.wantLog, logs.String())
			}
			if !tt.wantLog {
				return
			}
			var line struct{ Msg, Store string }
			if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
				t.Fatal(err)
			}
			// Copying the hint without the gateway's config would write the key to another store.
			if !strings.Contains(line.Msg, "--config <file>") || line.Store != "sqlite "+path {
				t.Fatalf("hint %q, store %q", line.Msg, line.Store)
			}
		})
	}
}

func TestStoreNameHidesThePostgresURL(t *testing.T) {
	tests := []struct {
		store config.Store
		want  string
	}{
		{config.Store{SQLite: "/data/transponder.db"}, "sqlite /data/transponder.db"},
		{config.Store{SQLite: "transponder.db", Postgres: (&url.URL{Scheme: "postgres", User: url.UserPassword("app", "pw"), Host: "db:5432", Path: "/tp"}).String()}, "postgres"},
	}
	for _, tt := range tests {
		if got := storeName(&config.Bootstrap{Store: tt.store}); got != tt.want {
			t.Errorf("storeName(%+v) = %q, want %q", tt.store, got, tt.want)
		}
	}
}

// TestServeWithoutBootstrapAdminKey starts the gateway with bootstrap_admin_key false: no key
// reaches stderr, and the log says how to make one.
func TestServeWithoutBootstrapAdminKey(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	off := false
	cfg := &config.Bootstrap{
		ListenAddr:        ln.Addr().String(),
		Store:             config.Store{SQLite: filepath.Join(t.TempDir(), "t.db")},
		LogLevel:          "info",
		BootstrapAdminKey: &off,
	}
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr lockedBuffer
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, ln, &stdout, &stderr) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve returned %v", err)
		}
	}()
	// The listener is open before serve starts, so the request waits until it serves.
	if status, body := get(t, "http://"+ln.Addr().String()+"/readyz", ""); status != http.StatusOK {
		t.Fatalf("readyz: status %d, body %s", status, body)
	}
	if strings.Contains(stderr.String(), "tp_") {
		t.Fatalf("a key was printed: %q", stderr.String())
	}
	if !strings.Contains(stdout.String(), "transponder keys create") {
		t.Fatalf("no hint in the log: %q", stdout.String())
	}
}

// TestKeysCreateExpiry checks that --expires-in and --expires-at set the stored expiry, and
// that a refused combination or time exits 1 and writes nothing.
func TestKeysCreateExpiry(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "transponder.db")
	first, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	cfgPath := filepath.Join(t.TempDir(), "transponder.yaml")
	if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf("store:\n  sqlite: %q\n", path)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(ctx, cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	create := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"keys", "create", "--config", cfgPath}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	const tolerance = time.Second
	stored := []struct {
		name   string
		args   []string
		within func(before, after time.Time) (time.Time, time.Time) // the window the expiry must fall in
	}{
		{"in", []string{"--name", "ci-in", "--expires-in", "720h"}, func(b, a time.Time) (time.Time, time.Time) {
			return b.Add(720 * time.Hour).Add(-tolerance), a.Add(720 * time.Hour).Add(tolerance)
		}},
		{"at", []string{"--name", "ci-at", "--expires-at", "2099-01-31T00:00:00Z"}, func(_, _ time.Time) (time.Time, time.Time) {
			want := time.Date(2099, 1, 31, 0, 0, 0, 0, time.UTC)
			return want.Add(-tolerance), want.Add(tolerance)
		}},
		{"none", []string{"--name", "forever"}, nil},
	}
	for _, tt := range stored {
		before := time.Now()
		if code, out, errOut := create(tt.args...); code != 0 {
			t.Fatalf("%s: code %d, stdout %q, stderr %q", tt.name, code, out, errOut)
		}
		after := time.Now()
		k, err := db.KeyByName(ctx, store.DefaultOrg, tt.args[1])
		if err != nil {
			t.Fatal(err)
		}
		if tt.within == nil {
			if !k.ExpiresAt.IsZero() {
				t.Errorf("%s: expires %v, want none", tt.name, k.ExpiresAt)
			}
			continue
		}
		lo, hi := tt.within(before, after)
		if k.ExpiresAt.Before(lo) || k.ExpiresAt.After(hi) {
			t.Errorf("%s: expires %v, want between %v and %v", tt.name, k.ExpiresAt, lo, hi)
		}
	}

	refused := []struct {
		name string
		args []string
		want string
	}{
		{"both", []string{"--name", "x", "--expires-in", "720h", "--expires-at", "2099-01-31T00:00:00Z"}, "not both"},
		{"past time", []string{"--name", "x", "--expires-at", "2001-01-01T00:00:00Z"}, "expires_at is in the past"},
		{"zero time", []string{"--name", "x", "--expires-at", "0001-01-01T00:00:00Z"}, `--expires-at "0001-01-01T00:00:00Z"`},
		{"bad time", []string{"--name", "x", "--expires-at", "tomorrow"}, `--expires-at "tomorrow"`},
		{"negative duration", []string{"--name", "x", "--expires-in", "-1h"}, `--expires-in "-1h"`},
		{"zero duration", []string{"--name", "x", "--expires-in", "0s"}, `--expires-in "0s"`},
		{"bad duration", []string{"--name", "x", "--expires-in", "soon"}, `--expires-in "soon"`},
		{"empty duration", []string{"--name", "x", "--expires-in", ""}, `--expires-in ""`},
	}
	for _, tt := range refused {
		code, out, errOut := create(tt.args...)
		if code != 1 || out != "" || !strings.Contains(errOut, tt.want) {
			t.Errorf("%s: code %d, stdout %q, stderr %q; want 1 and %q", tt.name, code, out, errOut, tt.want)
		}
	}
	keys, err := db.ListKeys(ctx, store.DefaultOrg)
	if err != nil || len(keys) != len(stored) {
		t.Fatalf("keys %d, %v; a refused create must write nothing", len(keys), err)
	}
}
