package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/raven-clown/transponder/internal/admin"
	"github.com/raven-clown/transponder/internal/auth"
	"github.com/raven-clown/transponder/internal/config"
	"github.com/raven-clown/transponder/internal/store"
)

const keysHelp = `usage: transponder keys create --name NAME [--config FILE] [--role admin|viewer|member] [--team TEAM]...

Creates an API key in the store the config names and prints its secret to stdout, and nothing
else. The secret is shown only this once. --role defaults to member, and --team may be given
more than once. The audit log records the key as made by cli. With SQLite, the database must
exist already: start transponder once with the same config first.
`

// cliActor is the audit actor of a key made from the command line.
const cliActor = "cli"

// teamsFlag collects every --team.
type teamsFlag []string

func (t *teamsFlag) String() string { return strings.Join(*t, ",") }

func (t *teamsFlag) Set(s string) error {
	if s == "" {
		return errors.New("a team name must not be empty")
	}
	*t = append(*t, s)
	return nil
}

// runKeys runs a transponder keys command.
func runKeys(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "create" {
		_, _ = fmt.Fprint(stderr, keysHelp)
		return 2
	}
	fs := flag.NewFlagSet("transponder keys create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to the YAML config file")
	name := fs.String("name", "", "the key's name: 1 to 64 letters, digits, dots, dashes or underscores")
	role := fs.String("role", string(auth.RoleMember), "admin, viewer or member")
	var teams teamsFlag
	fs.Var(&teams, "team", "a team the key belongs to; repeat it for more")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "transponder: keys create: unexpected argument %q\n%s", fs.Arg(0), keysHelp)
		return 2
	}
	cfg, err := config.Load(*configPath, os.Environ())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: %v\n", err)
		return 1
	}
	secret, err := createKey(context.Background(), cfg, *name, *role, teams, time.Now)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: keys create: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, secret)
	return 0
}

// createKey makes a key in the configured store and returns its secret.
func createKey(ctx context.Context, cfg *config.Bootstrap, name, role string, teams []string, now func() time.Time) (string, error) {
	if !admin.ValidKeyName(name) {
		return "", fmt.Errorf("--name %q: a name is 1 to 64 letters, digits, dots, dashes or underscores", name)
	}
	r, err := auth.ParseRole(role)
	if err != nil || role == "" {
		return "", fmt.Errorf("--role %q: want admin, viewer or member", role)
	}
	if len(teams) == 0 {
		teams = nil
	}
	// Opening SQLite creates the file, so a wrong path would get the key in a new, empty
	// database and the secret would fail against the real one.
	if cfg.Store.Postgres == "" {
		if _, err := os.Stat(cfg.Store.SQLite); errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("no SQLite database at %s; point store.sqlite at the gateway's database, or start transponder once with this config to create it", cfg.Store.SQLite)
		}
	}
	db, err := openStore(ctx, cfg.Store)
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	plain, hash, last4, err := auth.NewKey()
	if err != nil {
		return "", err
	}
	at := now()
	k := store.APIKey{OrgID: store.DefaultOrg, Name: name, Hash: hash, Last4: last4, Role: string(r),
		Teams: teams, CreatedAt: at, UpdatedAt: at, Source: store.SourceAPI}
	if _, err := admin.CreateKey(ctx, db, k, cliActor); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return "", fmt.Errorf("a key named %q already exists; pick another name, or rotate that key through the admin API", name)
		}
		return "", err
	}
	return plain, nil
}

// bootstrapAdmin makes the first admin key and prints it to stderr when there is none.
// Someone who signs in as an admin can make keys, so no key is printed for them; with
// bootstrap_admin_key false, start only says how to make one, so no secret reaches the logs.
func bootstrapAdmin(ctx context.Context, cfg *config.Bootstrap, keys store.KeyStore, oidc *auth.OIDC, logger *slog.Logger, stderr io.Writer) error {
	if oidc != nil && oidc.MapsAdmin() {
		return nil
	}
	if cfg.PrintsAdminKey() {
		return auth.EnsureAdmin(ctx, keys, time.Now, stderr)
	}
	has, err := keys.HasAdminKey(ctx, store.DefaultOrg, time.Now())
	if err != nil {
		return fmt.Errorf("checking for an admin key: %w", err)
	}
	if !has {
		// Warn, so a warn or error log level still shows that the admin API has no way in.
		// Without the gateway's own config the command would open another store.
		logger.WarnContext(ctx, "no admin key, and bootstrap_admin_key is false so none was made; make one with the config file and environment this gateway started with: transponder keys create --config <file> --name admin --role admin",
			"store", storeName(cfg))
	}
	return nil
}

// storeName says which store the key must go to, without the Postgres URL and its password.
func storeName(cfg *config.Bootstrap) string {
	if cfg.Store.Postgres != "" {
		return "postgres"
	}
	return "sqlite " + cfg.Store.SQLite
}
