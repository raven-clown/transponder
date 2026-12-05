package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestOutage(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"caller left", context.Canceled, true},
		{"timeout", fmt.Errorf("query: %w", context.DeadlineExceeded), true},
		{"refused", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, true},
		{"dropped", io.ErrUnexpectedEOF, true},
		{"connection failure", &pgconn.PgError{Code: "08006"}, true},
		{"too many connections", &pgconn.PgError{Code: "53300"}, true},
		{"server shutting down", &pgconn.PgError{Code: "57P01"}, true},
		{"cannot connect now", &pgconn.PgError{Code: "57P03"}, true},
		{"statement timeout", &pgconn.PgError{Code: "57014"}, true},
		// A query broken by a bad migration or a row that does not decode will not pass.
		{"undefined table", &pgconn.PgError{Code: "42P01"}, false},
		{"undefined column", &pgconn.PgError{Code: "42703"}, false},
		{"broken row", errors.New(`key "k" teams: invalid character 'x'`), false},
	}
	for _, tt := range tests {
		if got := outage(tt.err); got != tt.want {
			t.Errorf("%s: outage(%v) = %v, want %v", tt.name, tt.err, got, tt.want)
		}
	}
}
