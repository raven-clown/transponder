# Contributing

Thanks for helping out. Bug reports, docs fixes, tests and new features are all welcome, and every feature ships in the free build, so there is no closed part you can't touch.

## Finding something to work on

- Issues labeled `good first issue` are small and say exactly what to change.
- Issues labeled `help wanted` are bigger. Each one describes the proposed API, the behavior and the tests it needs.
- The milestones group issues by release. Start with the earliest one.
- The [mothership board](https://github.com/users/raven-clown/projects/3/views/1?filterQuery=is%3Aissue+is%3Aopen+no%3Aassignee+label%3A%22good+first+issue%22%2C%22help+wanted%22) lists every open `good first issue` and `help wanted` issue across airlock, rosetta, transponder and logbook that nobody has taken yet.

If you take an issue, leave a comment on it so nobody else picks it up. If you go quiet for two weeks, someone else may take it over.

## You don't need an issue first

A pull request without an issue is welcome. How to start depends on the size of the change:

- **Straight to a pull request:** bug fixes, docs, tests, a new provider, a price update, and anything else small enough to review in one sitting. The description says what changes and why, which is all an issue would have said.
- **A short design comment first:** a new endpoint, a new config key, a change to the store schema, the admin API or the [mothership contract](https://github.com/raven-clown/mothership/blob/main/CONTRACT.md), or a change that touches many packages. Write a few lines on what you want to do and how it looks to a user (the request, the config or the error), either in an issue or at the top of a draft pull request. A maintainer answers before you spend days on the code.

If you are not sure which one your change is, open the draft pull request and ask in it.

The issue forms are there when you want to report something without fixing it: a bug report, a feature request, a new adapter or a docs problem. Each one says what to include.

## Development setup

You need Go 1.26 or newer and [golangci-lint](https://golangci-lint.run/) v2.

```shell
git clone https://github.com/<your-username>/transponder.git
cd transponder

go test -race ./...      # all tests
golangci-lint run ./...  # linters
make check               # both, plus the coverage check CI runs
```

No cgo is needed. The SQLite and Postgres drivers are pure Go.

## Tests

Every change comes with tests. A pull request without them is only merged when there is nothing to test, such as a typo.

- A bug fix starts with a test that fails without the fix.
- A feature is covered for the normal case, the error cases and the edges the issue lists.
- Prefer table-driven tests with `t.Run` subtests and clear names.
- Test behavior through the public API. Don't test private helpers unless they hold real logic.
- Tests must pass with `-race` and must not depend on timing. Use channels or polling with a deadline, never a bare `time.Sleep`.
- No network calls in unit tests. Use `httptest` servers, the local OIDC provider in `internal/auth/authtest`, and the shared suites in `internal/store/storetest` and `internal/limits/limitstest`.
- Tests that need Postgres skip unless `TRANSPONDER_TEST_POSTGRES` holds the URL of a server, so `go test ./...` passes without one. CI runs them. To run them locally, `make test-postgres` starts a throwaway Postgres container with the image CI uses, runs `go test -count=1 ./...` against it and removes the container afterwards, also when a test fails or you press Ctrl+C. It needs Docker and picks a free port, or `PG_PORT` if you set it. On Windows, run it from Git Bash or WSL. `bash scripts/test-postgres.sh ./internal/store/...` runs only the packages you name. Other tests that need Docker or a real service go behind the `integration` build tag.
- A store method is tested in `internal/store/storetest`, the suite that runs against both SQLite and Postgres.
- CI fails if total coverage drops below 80%.

## Code style

- `gofmt` and `goimports`. The linters in `.golangci.yml` must pass.
- Wrap errors with context: `fmt.Errorf("loading config: %w", err)`. Return sentinel errors for cases callers check with `errors.Is`.
- Keep comments short and about why, not what. Every exported name has a doc comment.
- No new dependency without a reason in the pull request.
- No global state. Pass dependencies in.

## Commits and pull requests

- One change per pull request. A refactor and a feature are two pull requests.
- The pull request title follows [Conventional Commits](https://www.conventionalcommits.org/), such as `fix(auth): reject expired tokens` or `feat(admin): list audit records`. Pull requests are squash merged, so the title becomes the commit on `main`.
- If there is an issue, link it with `Closes #123`. If there is none, leave that line out.
- Describe what changed, why, and how you tested it. Say what you didn't test.
- Fill in the `Endpoints this touches` and `Providers this touches` lines of the template, and add your `CHANGELOG.md` line: the release notes are built from them.
- Keep the branch up to date with `main` and respond to review. A maintainer aims to give a first review within three days.

## How a pull request gets merged

`main` is protected. A pull request is merged only when all of these pass:

- a review approval from a code owner, given after the last push
- every review thread resolved
- the branch up to date with `main`
- these checks green: `test` on Linux, macOS and Windows, `lint`, `analyze` (CodeQL), `dependency review` and `pr title`. The Linux `test` job also runs the coverage check.

A pull request runs only what its files need, and every required check still reports:

- A pull request that changes only Markdown, `docs/`, `LICENSE` or the issue templates skips the Go jobs, and they report green within a minute. `README.md`, `docs/configuration.md` and `docs/self-hosting.md` are the exception: tests read them, so a change to them runs the tests.
- `test (macos-latest)` and `test (windows-latest)` run when a pull request touches a file whose behavior can differ by OS: a `_windows.go`, `_darwin.go`, `_unix.go`, `_linux.go` or `_other.go` file, `cmd/`, `bench/`, `internal/config`, `internal/secrets`, the SQLite store, `go.mod`, `go.sum` or a workflow. Otherwise they pass without running. Push to main and the nightly run always test on all three.
- `release dry run` builds only the linux/amd64 binary and image on a pull request. Push to main and the nightly run build every target and archive, and run the linux/arm64 image under QEMU.

Workflows from a fork wait for a maintainer to approve them before they run. Dependabot opens weekly pull requests for Go modules and GitHub Actions, and they go through the same checks.

## Backward compatibility

Until 1.0, a minor release may change the API, and the changelog says how to migrate. After 1.0, nothing public breaks without a major version.

Every user-visible change adds a line to `CHANGELOG.md` under Unreleased.

## Reporting a security problem

Don't open a public issue. Use GitHub's private vulnerability reporting on the repository instead.

## Code of conduct

Be kind and assume good intent. This project follows the [Contributor Covenant](https://www.contributor-covenant.org/version/2/1/code_of_conduct/).
