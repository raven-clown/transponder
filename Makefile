.PHONY: check test test-postgres lint cover

check: lint cover

test:
	go test -race ./...

# The whole suite with the Postgres tests, against a throwaway container.
test-postgres:
	bash scripts/test-postgres.sh

lint:
	golangci-lint run ./...

cover:
	go test -race -coverprofile=cover.out -covermode=atomic ./...
	go run github.com/vladopajic/go-test-coverage/v2@v2.21.0 --config=.testcoverage.yml
