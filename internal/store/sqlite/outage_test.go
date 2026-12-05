package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"testing"

	"modernc.org/sqlite"

	"github.com/raven-clown/transponder/internal/store"
	"github.com/raven-clown/transponder/internal/store/storetest"
)

// A broken row is a bug a retry will not fix, so it must not look like an outage.
func TestKeyByHashBrokenRowIsNotAnOutage(t *testing.T) {
	ctx := context.Background()
	db := openTemp(t)
	k := storetest.Key("k", "member")
	if err := db.CreateKey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if _, err := db.w.ExecContext(ctx, `UPDATE api_keys SET teams = 'x' WHERE name = 'k'`); err != nil {
		t.Fatal(err)
	}
	_, err := db.KeyByHash(ctx, k.Hash)
	if err == nil || errors.Is(err, store.ErrUnavailable) || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v, want a plain error", err)
	}
}

func TestOutage(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{context.Canceled, true},
		{fmt.Errorf("query: %w", context.DeadlineExceeded), true},
		{sql.ErrConnDone, true},
		{driver.ErrBadConn, true},
		{errors.New(`key "k" teams: invalid character 'x'`), false},
		{errors.New("sql: Scan error on column index 0"), false},
	}
	for _, tt := range tests {
		if got := outage(tt.err); got != tt.want {
			t.Errorf("outage(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

// TestOutageSQLiteCodes checks the result codes on errors the driver really returns, so a
// wrong code or mask cannot turn a busy or missing file back into a 500.
func TestOutageSQLiteCodes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	// A rollback journal and no busy timeout, so a reader is refused at once while another
	// connection holds the exclusive lock.
	path := filepath.Join(dir, "locked.db")
	holder := openRaw(t, path)
	if _, err := holder.ExecContext(ctx, `CREATE TABLE t (x)`); err != nil {
		t.Fatal(err)
	}
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.ExecContext(ctx, `ROLLBACK`) })
	reader := openRaw(t, path)
	_, busy := reader.ExecContext(ctx, `SELECT x FROM t`)
	_, cantOpen := openRaw(t, filepath.Join(dir, "missing", "x.db")).ExecContext(ctx, `SELECT 1`)
	_, syntax := openRaw(t, filepath.Join(dir, "other.db")).ExecContext(ctx, `SELEC 1`)

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"busy", busy, true},
		{"cannot open", cantOpen, true},
		// A broken query is a bug, not an outage.
		{"syntax error", syntax, false},
	}
	for _, tt := range tests {
		var se *sqlite.Error
		if !errors.As(tt.err, &se) {
			t.Fatalf("%s: err = %v (%T), want a *sqlite.Error", tt.name, tt.err, tt.err)
		}
		if got := outage(tt.err); got != tt.want {
			t.Errorf("%s: outage(code %d: %v) = %v, want %v", tt.name, se.Code(), tt.err, got, tt.want)
		}
	}
}

func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+url.PathEscape(path)+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
