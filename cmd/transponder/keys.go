package main

import (
	"context"
	"encoding/json"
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

const keysHelp = `usage: transponder keys create --name NAME [--config FILE] [--role admin|viewer|member] [--team TEAM]... [--expires-in DURATION | --expires-at TIME]
       transponder keys list [--config FILE] [--json]
       transponder keys disable --name NAME [--config FILE]
       transponder keys enable --name NAME [--config FILE]

create makes an API key in the store the config names and prints its secret to stdout, and nothing
else. The secret is shown only this once. --role defaults to member, and --team may be given
more than once. --expires-in takes a Go duration such as 720h and ends the key that long from
now; --expires-at takes an RFC 3339 time. Give at most one. Without either the key does not
expire. list prints each key's name, role, teams, disabled flag, expiry and last four
characters, never a secret, one key per line, or a JSON array with --json. disable and enable
switch a key off or on, skipping the last_admin check, and warn on stderr when no usable admin
key is left. The audit log records each change as made by cli. With SQLite, the database must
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
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, keysHelp)
		return 2
	}
	switch args[0] {
	case "create":
		return keysCreate(args[1:], stdout, stderr)
	case "list":
		return keysList(args[1:], stdout, stderr)
	case "disable", "enable":
		return keysSetDisabled(args[0], args[1:], stdout, stderr)
	}
	_, _ = fmt.Fprint(stderr, keysHelp)
	return 2
}

// keysCreate runs transponder keys create.
func keysCreate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transponder keys create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to the YAML config file")
	name := fs.String("name", "", "the key's name: 1 to 64 letters, digits, dots, dashes or underscores")
	role := fs.String("role", string(auth.RoleMember), "admin, viewer or member")
	var teams teamsFlag
	fs.Var(&teams, "team", "a team the key belongs to; repeat it for more")
	expiresIn := fs.String("expires-in", "", "how long the key lasts, as a Go duration such as 720h")
	expiresAt := fs.String("expires-at", "", "the RFC 3339 time the key stops working")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "transponder: keys create: unexpected argument %q\n%s", fs.Arg(0), keysHelp)
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	now := time.Now()
	expires, err := expiryFlags(set["expires-in"], *expiresIn, set["expires-at"], *expiresAt, now)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: keys create: %v\n", err)
		return 1
	}
	cfg, err := config.Load(*configPath, os.Environ())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: %v\n", err)
		return 1
	}
	secret, err := createKey(context.Background(), cfg, *name, *role, teams, expires, time.Now)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: keys create: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, secret)
	return 0
}

// expiryFlags turns --expires-in or --expires-at into the key's expiry, zero when neither is
// given. The flags are told apart by whether they were set, so an empty value is refused.
func expiryFlags(inSet bool, expiresIn string, atSet bool, expiresAt string, now time.Time) (time.Time, error) {
	switch {
	case inSet && atSet:
		return time.Time{}, errors.New("give --expires-in or --expires-at, not both")
	case inSet:
		d, err := time.ParseDuration(expiresIn)
		if err != nil || d <= 0 {
			return time.Time{}, fmt.Errorf("--expires-in %q: want a Go duration above zero such as 720h", expiresIn)
		}
		return now.Add(d), nil
	case atSet:
		t, err := time.Parse(time.RFC3339Nano, expiresAt)
		if err != nil || t.IsZero() {
			return time.Time{}, fmt.Errorf("--expires-at %q: want an RFC 3339 time such as 2027-01-31T00:00:00Z", expiresAt)
		}
		return t, nil
	}
	return time.Time{}, nil
}

// keysList runs transponder keys list. It never prints a secret or hash.
func keysList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("transponder keys list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to the YAML config file")
	asJSON := fs.Bool("json", false, "print a JSON array instead of one key per line")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "transponder: keys list: unexpected argument %q\n%s", fs.Arg(0), keysHelp)
		return 2
	}
	cfg, err := config.Load(*configPath, os.Environ())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: %v\n", err)
		return 1
	}
	keys, err := listKeys(context.Background(), cfg)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: keys list: %v\n", err)
		return 1
	}
	// A stored role the gateway cannot parse grants nothing, but it must not look like member.
	for _, k := range keys {
		if _, err := auth.ParseRole(k.Role); err != nil {
			_, _ = fmt.Fprintf(stderr, "transponder: warning: key %q has an unknown stored role %q\n", k.Name, k.Role)
		}
	}
	if *asJSON {
		rows := make([]keyRow, 0, len(keys))
		for _, k := range keys {
			rows = append(rows, toKeyRow(k))
		}
		if err := json.NewEncoder(stdout).Encode(rows); err != nil {
			_, _ = fmt.Fprintf(stderr, "transponder: keys list: %v\n", err)
			return 1
		}
		return 0
	}
	for _, k := range keys {
		r := toKeyRow(k)
		teams := strings.Join(r.Teams, ",")
		if teams == "" {
			teams = "-"
		}
		expires := "-"
		if r.ExpiresAt != nil {
			expires = *r.ExpiresAt
		}
		_, _ = fmt.Fprintf(stdout, "%s\t%s\t%s\t%t\t%s\t%s\n", r.Name, r.Role, teams, r.Disabled, expires, r.Last4)
	}
	return 0
}

// keyRow is one key as transponder keys list prints it.
type keyRow struct {
	Name      string   `json:"name"`
	Role      string   `json:"role"`
	Teams     []string `json:"teams"`
	Disabled  bool     `json:"disabled"`
	ExpiresAt *string  `json:"expires_at"`
	Last4     string   `json:"last4"`
}

func toKeyRow(k store.APIKey) keyRow {
	teams := k.Teams
	if teams == nil {
		teams = []string{}
	}
	var expires *string
	if !k.ExpiresAt.IsZero() {
		s := k.ExpiresAt.UTC().Format(time.RFC3339Nano)
		expires = &s
	}
	return keyRow{Name: k.Name, Role: k.Role, Teams: teams, Disabled: k.Disabled, ExpiresAt: expires, Last4: k.Last4}
}

// keysSetDisabled runs transponder keys disable or enable.
func keysSetDisabled(verb string, args []string, _ io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("transponder keys "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to the YAML config file")
	name := fs.String("name", "", "the key's name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "transponder: keys %s: unexpected argument %q\n%s", verb, fs.Arg(0), keysHelp)
		return 2
	}
	cfg, err := config.Load(*configPath, os.Environ())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: %v\n", err)
		return 1
	}
	if err := setKeyDisabled(context.Background(), cfg, *name, verb == "disable", time.Now, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: keys %s: %v\n", verb, err)
		return 1
	}
	return 0
}

// openExisting opens the configured store for a command that reads or changes keys. With SQLite
// it refuses a missing file first, since opening it would create an empty database.
func openExisting(ctx context.Context, cfg config.Store) (database, error) {
	if cfg.Postgres == "" {
		if _, err := os.Stat(cfg.SQLite); errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("no SQLite database at %s; point store.sqlite at the gateway's database, or start transponder once with this config to create it", cfg.SQLite)
		}
	}
	return openStore(ctx, cfg)
}

// listKeys returns every key in the configured store, sorted by name.
func listKeys(ctx context.Context, cfg *config.Bootstrap) ([]store.APIKey, error) {
	db, err := openExisting(ctx, cfg.Store)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	return db.ListKeys(ctx, store.DefaultOrg)
}

// setKeyDisabled switches the key name off or on in the configured store. Once the change is
// written, a failed admin check or a missing admin key only warns on stderr: the write stands.
func setKeyDisabled(ctx context.Context, cfg *config.Bootstrap, name string, disabled bool, now func() time.Time, stderr io.Writer) error {
	if !admin.ValidKeyName(name) {
		return fmt.Errorf("--name %q: a name is 1 to 64 letters, digits, dots, dashes or underscores", name)
	}
	db, err := openExisting(ctx, cfg.Store)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	at := now()
	if _, err := admin.SetKeyDisabled(ctx, db, store.DefaultOrg, name, disabled, at, cliActor); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("no key named %q", name)
		}
		return err
	}
	has, err := db.HasAdminKey(ctx, store.DefaultOrg, at)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "transponder: warning: key updated, could not check for remaining admin keys: %v\n", err)
		return nil
	}
	if !has {
		_, _ = fmt.Fprintln(stderr, "transponder: warning: no usable admin key is left; make one with transponder keys create --name NAME --role admin, or sign in through an OIDC admin mapping")
	}
	return nil
}

// createKey makes a key in the configured store and returns its secret. expires is zero for a
// key that does not expire.
func createKey(ctx context.Context, cfg *config.Bootstrap, name, role string, teams []string, expires time.Time, now func() time.Time) (string, error) {
	if !admin.ValidKeyName(name) {
		return "", fmt.Errorf("--name %q: a name is 1 to 64 letters, digits, dots, dashes or underscores", name)
	}
	r, err := auth.ParseRole(role)
	if err != nil || role == "" {
		return "", fmt.Errorf("--role %q: want admin, viewer or member", role)
	}
	if err := admin.CheckExpiry(expires, now()); err != nil {
		return "", err
	}
	if len(teams) == 0 {
		teams = nil
	}
	db, err := openExisting(ctx, cfg.Store)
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
		Teams: teams, ExpiresAt: expires, CreatedAt: at, UpdatedAt: at, Source: store.SourceAPI}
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
