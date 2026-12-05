#!/usr/bin/env bash
# Runs the test suite with the Postgres tests on, against a throwaway
# container that is removed when the tests end, fail or are interrupted.
#
#   scripts/test-postgres.sh              # go test -count=1 ./...
#   scripts/test-postgres.sh ./internal/store/...
#   PG_PORT=5433 scripts/test-postgres.sh # a fixed host port instead of a free one
set -u

cd "$(dirname "$0")/.." || exit 1

if ! command -v docker >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
	echo "make test-postgres needs Docker: install it or start it, then run this again" >&2
	exit 1
fi

# The image comes from ci.yml so the two cannot drift apart.
image=$(grep -o -m 1 'postgres:[^ ]*@sha256:[0-9a-f]*' .github/workflows/ci.yml)
if [ -z "$image" ]; then
	echo "no postgres image found in .github/workflows/ci.yml" >&2
	exit 1
fi

name="transponder-test-postgres-$$"
cleanup() {
	docker rm -f "$name" >/dev/null 2>&1
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

publish="127.0.0.1::5432"
if [ -n "${PG_PORT:-}" ]; then
	publish="127.0.0.1:${PG_PORT}:5432"
fi

echo "starting $image as $name"
if ! docker run -d --name "$name" -e POSTGRES_PASSWORD=postgres -p "$publish" "$image" >/dev/null; then
	exit 1
fi

port=$(docker port "$name" 5432/tcp | head -n 1 | sed 's/.*://')
if [ -z "$port" ]; then
	echo "could not read the port of $name" >&2
	exit 1
fi

# Asking over TCP skips the temporary server the image runs during its first start.
ready=""
for _ in $(seq 1 60); do
	if docker exec "$name" pg_isready -q -h 127.0.0.1 -U postgres; then
		ready=1
		break
	fi
	sleep 1
done
if [ -z "$ready" ]; then
	echo "postgres in $name was not ready after 60s" >&2
	docker logs "$name" >&2
	exit 1
fi

export TRANSPONDER_TEST_POSTGRES="postgres://postgres:postgres@127.0.0.1:${port}/postgres?sslmode=disable"
echo "TRANSPONDER_TEST_POSTGRES=$TRANSPONDER_TEST_POSTGRES"

if [ $# -eq 0 ]; then
	set -- ./...
fi
go test -count=1 "$@"
