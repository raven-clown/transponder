package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/store"
	"github.com/raven-clown/transponder/internal/store/postgres"
	"github.com/raven-clown/transponder/internal/store/sqlite"
)

// demoKey is an API key the demo knows in advance, so its traffic and its README can use it.
type demoKey struct {
	name string
	role auth.Role
}

// demoKeys are the callers of the demo. The limits in demo/transponder.yaml name them.
var demoKeys = []demoKey{
	{"alice", auth.RoleMember},
	{"bob", auth.RoleMember},
	{"batch", auth.RoleMember},  // 10 calls a minute
	{"trial", auth.RoleMember},  // a fifth of a cent a day
	{"viewer", auth.RoleViewer}, // may read /metrics on the gateway's port
}

// adminKey is seeded only where the gateway cannot print its own: with two replicas, the
// one that makes it is not known in advance.
var adminKey = demoKey{"admin", auth.RoleAdmin}

// secret is the key itself. A real key is random and shown once; these are fixed and
// public, which is only fit for a demo on your own machine.
func (k demoKey) secret() string { return "tp_demo_" + k.name }

// seedTarget is the store to seed: a SQLite file, or Postgres when postgres is set.
type seedTarget struct {
	sqlite   string
	postgres string
	admin    bool
}

func (s seedTarget) String() string {
	if s.postgres != "" {
		return "Postgres"
	}
	return s.sqlite
}

func (s seedTarget) keys() []demoKey {
	if s.admin {
		return append(slices.Clone(demoKeys), adminKey)
	}
	return demoKeys
}

func runSeed(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var to seedTarget
	fs.StringVar(&to.sqlite, "db", "./transponder.db", "path of the SQLite store transponder will open")
	fs.StringVar(&to.postgres, "postgres", "", "URL of the Postgres store transponder will open, used instead of -db")
	fs.BoolVar(&to.admin, "admin", false, "also create the admin key tp_demo_admin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	created, err := seed(ctx, to, time.Now())
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "seed: %d of %d demo keys created in %s\n", created, len(to.keys()), to)
	return nil
}

type keyStore interface {
	store.KeyStore
	Close() error
}

// seed creates the demo keys in the store, as the admin API would. Keys that are there
// already are left alone, so it can run on every start.
func seed(ctx context.Context, to seedTarget, now time.Time) (int, error) {
	var db keyStore
	var err error
	if to.postgres != "" {
		db, err = postgres.Open(ctx, to.postgres)
	} else {
		db, err = sqlite.Open(ctx, to.sqlite)
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()
	created := 0
	for _, k := range to.keys() {
		secret := k.secret()
		err := db.CreateKey(ctx, store.APIKey{
			OrgID: store.DefaultOrg, Name: k.name, Hash: auth.HashKey(secret), Last4: secret[len(secret)-4:],
			Role: string(k.role), CreatedAt: now,
		})
		switch {
		case errors.Is(err, store.ErrConflict):
		case err != nil:
			return created, fmt.Errorf("creating the key %s: %w", k.name, err)
		default:
			created++
		}
	}
	return created, nil
}
