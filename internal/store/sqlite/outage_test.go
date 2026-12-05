package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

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
