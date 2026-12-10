package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/config"
	"github.com/raven-clown/transponder/internal/store"
	"github.com/raven-clown/transponder/internal/store/postgres/pgtest"
	"github.com/raven-clown/transponder/internal/store/sqlite"
)

func TestKeysManage(t *testing.T) {
	tests := map[string]func(t *testing.T) string{
		"sqlite": func(t *testing.T) string {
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
			testKeysManage(t, storeYAML(t))
		})
	}
}

func testKeysManage(t *testing.T, storeYAML string) {
	ctx := context.Background()
	cfgPath := filepath.Join(t.TempDir(), "transponder.yaml")
	if err := os.WriteFile(cfgPath, []byte(storeYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(append(args, "--config", cfgPath), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	cfg, err := config.Load(cfgPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	// authenticates reports whether secret still gets in, as a request to the gateway would.
	authenticates := func(secret string) bool {
		db, err := openStore(ctx, cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/models", nil)
		r.Header.Set("Authorization", "Bearer "+secret)
		_, err = auth.NewAuthenticator(db, time.Now).Authenticate(r)
		return err == nil
	}
	audit := func() []store.AuditRecord {
		db, err := openStore(ctx, cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		recs, err := db.ListAudit(ctx, store.AuditQuery{OrgID: store.DefaultOrg, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}

	code, adminSecret, errOut := invoke("keys", "create", "--name", "ops", "--role", "admin")
	if code != 0 || errOut != "" {
		t.Fatalf("create ops: code %d, stderr %q", code, errOut)
	}
	adminSecret = strings.TrimSuffix(adminSecret, "\n")
	code, botSecret, errOut := invoke("keys", "create", "--name", "bot", "--team", "platform")
	if code != 0 || errOut != "" {
		t.Fatalf("create bot: code %d, stderr %q", code, errOut)
	}
	botSecret = strings.TrimSuffix(botSecret, "\n")

	t.Run("list text", func(t *testing.T) {
		code, out, errOut := invoke("keys", "list")
		if code != 0 || errOut != "" {
			t.Fatalf("code %d, stderr %q", code, errOut)
		}
		// Sorted by name.
		want := []string{"bot\tmember\tplatform\tfalse\t-\t" + botSecret[len(botSecret)-4:], "ops\tadmin\t-\tfalse\t-\t" + adminSecret[len(adminSecret)-4:]}
		if got := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("lines %q, want %q", got, want)
		}
		if strings.Contains(out, adminSecret) || strings.Contains(out, botSecret) {
			t.Fatalf("list printed a secret: %q", out)
		}
	})

	t.Run("list json", func(t *testing.T) {
		code, out, errOut := invoke("keys", "list", "--json")
		if code != 0 || errOut != "" {
			t.Fatalf("code %d, stderr %q", code, errOut)
		}
		if strings.Contains(out, adminSecret) || strings.Contains(out, botSecret) || strings.Contains(out, "hash") {
			t.Fatalf("list printed a secret or hash: %q", out)
		}
		var rows []map[string]any
		if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 2 {
			t.Fatalf("rows %v, %v", rows, err)
		}
		for _, row := range rows {
			if _, ok := row["secret"]; ok {
				t.Fatalf("row carries a secret: %v", row)
			}
		}
		if rows[0]["name"] != "bot" || rows[0]["role"] != "member" || rows[0]["last4"] != botSecret[len(botSecret)-4:] || rows[0]["disabled"] != false || rows[0]["expires_at"] != nil {
			t.Fatalf("row %v", rows[0])
		}
	})

	t.Run("disable then enable", func(t *testing.T) {
		if !authenticates(botSecret) {
			t.Fatal("bot cannot sign in before it is disabled")
		}
		if code, _, errOut := invoke("keys", "disable", "--name", "bot"); code != 0 || errOut != "" {
			t.Fatalf("disable: code %d, stderr %q", code, errOut)
		}
		if authenticates(botSecret) {
			t.Fatal("disabled key still gets in")
		}
		if _, out, _ := invoke("keys", "list"); !strings.Contains(out, "bot\tmember\tplatform\ttrue\t") {
			t.Fatalf("list after disable: %q", out)
		}
		if code, _, errOut := invoke("keys", "enable", "--name", "bot"); code != 0 || errOut != "" {
			t.Fatalf("enable: code %d, stderr %q", code, errOut)
		}
		if !authenticates(botSecret) {
			t.Fatal("enabled key does not get in")
		}
	})

	t.Run("audit", func(t *testing.T) {
		// Each change is one update by cli on bot; the disable is the one that sets disabled.
		var found bool
		for _, rec := range audit() {
			if rec.Actor != "cli" || rec.Action != "update" || rec.Kind != "keys" || rec.Resource != "bot" {
				continue
			}
			var diff struct{ Before, After map[string]any }
			if err := json.Unmarshal(rec.Diff, &diff); err != nil {
				t.Fatalf("diff %s: %v", rec.Diff, err)
			}
			if strings.Contains(string(rec.Diff), botSecret) {
				t.Fatalf("the audit diff carries the secret: %s", rec.Diff)
			}
			if diff.Before["disabled"] == false && diff.After["disabled"] == true {
				found = true
			}
		}
		if !found {
			t.Fatal("no cli update record for the disable")
		}
	})

	t.Run("unknown and bad names write nothing", func(t *testing.T) {
		before := len(audit())
		for _, args := range [][]string{{"keys", "disable", "--name", "ghost"}, {"keys", "enable", "--name", "ghost"}, {"keys", "disable"}} {
			code, out, errOut := invoke(args...)
			if code != 1 || out != "" || errOut == "" {
				t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, out, errOut)
			}
		}
		if _, _, errOut := invoke("keys", "disable", "--name", "ghost"); !strings.Contains(errOut, `no key named "ghost"`) {
			t.Fatalf("stderr %q", errOut)
		}
		if after := len(audit()); after != before {
			t.Fatalf("audit records %d, want %d", after, before)
		}
	})

	t.Run("last admin warns and is allowed", func(t *testing.T) {
		code, _, errOut := invoke("keys", "disable", "--name", "ops")
		if code != 0 || !strings.Contains(errOut, "no usable admin key is left") {
			t.Fatalf("code %d, stderr %q", code, errOut)
		}
		if authenticates(adminSecret) {
			t.Fatal("disabled admin key still gets in")
		}
		if code, _, errOut := invoke("keys", "enable", "--name", "ops"); code != 0 || errOut != "" {
			t.Fatalf("enable ops: code %d, stderr %q", code, errOut)
		}
	})
}

// TestKeysManageNeedsTheDatabase checks that list and disable refuse a SQLite path the gateway
// never used, as create does, rather than making an empty database there.
func TestKeysManageNeedsTheDatabase(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "elsewhere.db")
	cfgPath := filepath.Join(dir, "transponder.yaml")
	if err := os.WriteFile(cfgPath, fmt.Appendf(nil, "store:\n  sqlite: %q\n", missing), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"keys", "list"}, {"keys", "disable", "--name", "admin"}} {
		var stdout, stderr bytes.Buffer
		code := run(append(args, "--config", cfgPath), &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "no SQLite database") {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("the database was created: %v", err)
	}
}

// TestKeysDisableRefusesFileKey checks that a key declared in the YAML file is not switched off
// from the command line: the next start would put it back.
func TestKeysDisableRefusesFileKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "transponder.db")
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_, hash, last4, _ := auth.NewKey()
	if err := db.CreateKey(ctx, store.APIKey{OrgID: store.DefaultOrg, Name: "pinned", Hash: hash, Last4: last4, Role: "member", Source: store.SourceFile, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	cfgPath := filepath.Join(dir, "transponder.yaml")
	if err := os.WriteFile(cfgPath, fmt.Appendf(nil, "store:\n  sqlite: %q\n", path), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"keys", "disable", "--config", cfgPath, "--name", "pinned"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "declared in the YAML file") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	db, err = sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	k, err := db.KeyByName(ctx, store.DefaultOrg, "pinned")
	if err != nil {
		t.Fatal(err)
	}
	if k.Disabled {
		t.Fatal("the refused disable still set the disabled flag")
	}
}

// TestKeysListWarnsOnUnknownRole checks that a stored role the gateway cannot parse is shown as
// stored and flagged on stderr, not reported as member.
func TestKeysListWarnsOnUnknownRole(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "transponder.db")
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_, hash, last4, _ := auth.NewKey()
	if err := db.CreateKey(ctx, store.APIKey{OrgID: store.DefaultOrg, Name: "odd", Hash: hash, Last4: last4, Role: "owner", Source: store.SourceAPI, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	cfgPath := filepath.Join(dir, "transponder.yaml")
	if err := os.WriteFile(cfgPath, fmt.Appendf(nil, "store:\n  sqlite: %q\n", path), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"keys", "list", "--config", cfgPath}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), "odd\towner\t") || !strings.Contains(stderr.String(), `unknown stored role "owner"`) {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}
