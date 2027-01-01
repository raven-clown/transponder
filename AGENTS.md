# AGENTS.md

Instructions for coding agents working in this repository. Keep this file current: when a command, a package layout or a rule changes, update it in the same commit.

## Project

transponder is an LLM gateway in one Go binary. It serves OpenAI-compatible `/v1/chat/completions`, `/v1/responses` (a passthrough to OpenAI-dialect targets) and `/v1/embeddings` and Anthropic-compatible `/v1/messages` and `/v1/messages/count_tokens` in front of 27 provider types, among them Anthropic, OpenAI, Gemini, Ollama, vLLM and llama.cpp, falls back across providers, records usage and cost per user, and enforces budgets. Its configuration lives in SQL and is managed through a JSON admin API under `/admin/v1/`. It is used by teams that want per-user model spend and limits from their existing OIDC provider, and by the other mothership projects for chat and embeddings. The design is in `docs/design.md`.

It is one of four projects described in the shared contract at https://github.com/raven-clown/mothership/blob/main/CONTRACT.md. Follow the contract. A change to how the projects connect goes to the contract first.

## Commands

```shell
go build ./...
go test -race ./...
golangci-lint run ./...
make check   # lint plus tests with the 80% coverage check
make test-postgres   # every test, Postgres ones included, against a throwaway container (needs Docker; Git Bash or WSL on Windows)
```

Run the gateway locally (SQLite in the working directory, admin key on stderr):

```shell
go run ./cmd/transponder
go run ./cmd/transponder --config transponder.yaml
```

Run the demo and check it (Docker with Compose v2):

```shell
cd demo && docker compose up --build -d --wait && ./check.sh
docker compose down -v
```

The same demo with two replicas on Postgres:

```shell
cd demo && docker compose -f docker-compose.yml -f docker-compose.replicas.yml up --build -d --wait && ./check.sh && ./check-replicas.sh
docker compose -f docker-compose.yml -f docker-compose.replicas.yml down -v
```

Measure speed (see `docs/benchmarks.md`): the Go benchmarks of the hot paths, and the load suite against a built binary:

```shell
go test -run '^$' -bench . -benchmem ./internal/...
go build -o transponder ./cmd/transponder && go run ./bench run -bin ./transponder -count 3
```

On Windows without gcc, `-race` is not available: run `go test ./...` locally and let CI run the race detector.

Tests that need Postgres are skipped unless `TRANSPONDER_TEST_POSTGRES` holds the URL of a server, such as `postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable`. Each test works in a schema of its own and drops it. CI sets the variable in the `test (ubuntu-latest)` job, which also runs the coverage check.

## Layout

Planned in `docs/design.md` section 4. Update this list as packages land, and list only packages that exist.

- `cmd/transponder`: main, flags, bootstrap config, server start, and `keys.go` for `transponder keys create`, `list`, `disable` and `enable`, which work on the store without the admin API
- `internal/config`: bootstrap YAML, env overrides, and the providers and routes declared in the file
- `internal/auth`: OIDC JWT verification with a cached JWKS, API keys, identity and roles; `internal/auth/authtest` is a local OIDC provider for tests
- `internal/server`: HTTP mux, middleware, gateway handlers. `upstream.go` runs the fallback over a call's targets, the slot queue and the 429 for rate limits, `precheck.go` checks a target's adapter without a call, `stream.go` holds the attempt clocks, and `estimate.go` the local `count_tokens` estimate
- `internal/admin`: `/admin/v1` handlers, pagination, `If-Match` versions and audit writes. Every write goes through `commit`, which runs it with its audit record in one `UpdateConfig` (`writeAudited`) and then reloads. `CreateKey` and `SetKeyDisabled`, for `transponder keys create`, `disable` and `enable`, use `writeAudited` too, with the `cli` actor and no reload. `spec_test.go` checks that the served routes and `api/openapi.yaml` match both ways and validates every response the tests get against the file, so a new endpoint goes in the file first
- `internal/schema`: canonical request, response, stream and usage types
- `internal/dialect/openai`, `internal/dialect/anthropic`, `internal/dialect/gemini`: each wire format to and from the canonical types, in both directions, with usage parsing
- `internal/sse`: server-sent event reading and writing shared by the dialects
- `internal/router`: routes, the plan of targets for a call and the cooldown of failing ones, and in `access.go` the `allow` list of a route and who it lets in
- `internal/provider`, `internal/provider/<name>`: the Provider interface, the shared `Error` type and one adapter per backend, each tested against an `httptest` server. An adapter that converts requests into a format of its own and can refuse one there (Gemini, Anthropic) also implements `Checker`. The gateway runs it on a full target just before the call would wait for it, so a call does not wait for a slot it could not use, and when a plain call's attempt clock runs out, so the attempt is cut only for a target that could take the call. Its checks and its calls share one encode function
- `internal/provider/registry`: every provider type in one list. A new provider is a package under `internal/provider` plus one entry there; config validation, `buildRouter` and the free flag for pricing all read it. `TestReadmeProviderTable` builds every type and fails until the README's provider table has its row, with the dialect, default base URL and capabilities the adapter really has
- `internal/store`, `internal/store/sqlite`, `internal/store/postgres`: store interfaces, and SQLite and Postgres (through `pgx`) behind them, each with embedded migrations in its own `migrations` directory
- `internal/store/storetest`: the test suite both stores pass, and the check that migrations follow expand and contract. `internal/store/postgres/pgtest` gives a test an empty Postgres schema
- `internal/pricing`: the embedded price table in `prices.yaml` and cost math in nano-USD
- `internal/limits`: profiles, budgets and the limiter (reserve, then settle), with counters behind a `Store` interface: `MemoryStore` in one process, `Failover` for `on_store_error`, and the shared one in `internal/store/postgres/counters.go`. `internal/limits/limitstest` is the suite every counter store passes
- `internal/tokens`: the token estimate used when a provider reports no usage
- `internal/runtime`: the live config and its reload. Each replica checks `config_version` every 2 seconds and swaps in a new snapshot; a call keeps the snapshot it started with. A write to the runtime config goes through `store.ConfigStore.UpdateConfig`, which raises the version in the same transaction
- `internal/telemetry`: the JSON logger, the Prometheus registry and gateway metrics served on `/metrics`, and the tracer with its OTLP/HTTP exporter. `internal/server/observe.go` is where requests, attempts and fallbacks are reported to them. Nothing that goes on a span or a label may hold prompt, completion or provider error text
- `internal/secrets`: provider keys sealed with AES-256-GCM under `secrets_key`, bound to the item they belong to. With SQLite and no `secrets_key`, `transponder.key` next to the database holds a generated one
- Runtime config in the store: providers, routes, budgets and profiles are rows of `config_items` (kind, id, JSON body, sealed secret, a provider's sealed header values in `secret_headers`, version, source). At start `admin.SyncFile` writes the file's items there as `source: file`, and every reload builds the router and limits from `admin.Runtime`, which reads the store and keeps the file's provider keys out of it. An admin write that would leave a config `Runtime` cannot load is rolled back with 400 `invalid_config`
- `api/openapi.yaml`: the admin API description, embedded by package `api` and served at `/admin/v1/openapi.yaml`
- `bench/`: the load suite, a fake upstream with fixed latency and body size and a fixed-rate load tool; not part of the gateway. Hot-path Go benchmarks live next to their code in `*_bench_test.go` and use only APIs v0.2.4 has too, so the same files run on the old tag; `internal/auth/oidc_bench_test.go`, `internal/dialect/openai/responses_bench_test.go` and `internal/store/sqlite/usage_bench_test.go` measure what v0.2.4 lacks and are left out of that copy, and `bench run -skip responses` leaves out the load scenarios v0.2.4 cannot answer. `cmd/transponder/pprof.go` serves pprof only in a build with `-tags pprof`
- `docs/`: `design.md` is the approved plan, `architecture.md` the code as built and why, `configuration.md` every config key. `TestConfigReference` in `internal/config` fails when a key, its environment variable or its default is missing from `configuration.md`, and `TestDocsConfigExamples` in `cmd/transponder` loads every YAML example in it with `--config-test`. `self-hosting.md` is the guide to serving your own models, and the same test loads its examples, so CI runs the tests when it changes
- `demo/`: the Docker Compose demo with Prometheus, Grafana and Jaeger. `demo/sim` is its fake provider, key seeder and traffic, and is not part of the gateway. A change to a metric name or label must keep `demo/grafana/dashboards/transponder.json` working; `go test ./demo/...` checks every query names a metric the gateway serves, and the `demo` CI job runs the stack

## Rules

- Follow CONTRIBUTING.md: tests with every change, a failing test first for a bug fix, table-driven tests, no network in unit tests, no bare `time.Sleep`.
- A schema change adds the next numbered migration to `internal/store/sqlite/migrations` and `internal/store/postgres/migrations`, to both unless the table is used by one store only (the shared limit counters live only in Postgres). A store method is added to both stores and to the suite in `internal/store/storetest`. Migrations follow expand and contract: one only adds tables, indexes and columns that are nullable or have a default. A removal or rename waits for a later release and starts with `-- contract: <what and why>`.
- Commit after every change, with a Conventional Commits message, and push it.
- Never commit straight to `main`. Start each piece of work on its own branch off `main`, named `feat/<topic>`, `fix/<topic>`, `ci/<topic>` or `docs/<topic>`, and push it after every commit.
- When the work is done, open a pull request with a Conventional Commits title and a plain English description. Wait until every required check is green: the three test jobs, lint, analyze, dependency review and pr title. On a pull request the macOS and Windows jobs run only when an OS-sensitive file changed (the `os` list in `.github/workflows/ci.yml`) and pass without running otherwise, and a docs-only pull request skips every Go job. Push to main and the nightly run test everything. A macOS job cancelled while waiting for a runner is not a failure: rerun it with `gh run rerun <id> --failed`.
- Then merge it with `gh pr merge <n> --squash --delete-branch --admin --subject "<pr title> (#<n>)" --body ""` (the explicit subject and empty body keep a co-author trailer off the squash commit) and delete the local branch with `git switch main && git pull && git branch -D <branch>`. Never merge a red pull request, and never force-push `main`.
- Fill in `.github/PULL_REQUEST_TEMPLATE.md`, including the project checks. Issues use the forms in `.github/ISSUE_TEMPLATE/`: bug report, feature request, new adapter and docs.
- Release after every finished plan, at the latest main: a `chore(release): vX.Y.Z` pull request moves the Unreleased entries in CHANGELOG.md under the version, and once it merges, `gh release create vX.Y.Z --target <merge commit> --notes ""` tags that commit. The release workflow then attaches the binaries, pushes the image to GHCR, and writes `release.json` and the release notes from the CHANGELOG lines each pull request added, with its author and the endpoints and providers its description says it touches, so fill in those lines of the pull request template. Run `gh release list` first: a release made after a higher one must not become Latest. A finished plan bumps the minor version, a fix-only release the patch. Check that no release pull request is open before merging anything else.
- Never mention AI, assistants or code generation in code, comments, docs, commit messages, pull requests or issues.
- Never add `Co-Authored-By`, `Generated with` or similar trailers.
- No em-dashes. Keep comments short and about why.
- Every feature ships in the free build. Never add a license check or a paid-only code path.
- Update CHANGELOG.md under Unreleased for anything users will notice, and update README.md when usage changes.
