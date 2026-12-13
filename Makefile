export CGO_ENABLED := 0
BIN ?= $(CURDIR)/bin
.PHONY: all build test vet verify check integration
all: build

build:
	mkdir -p "$(BIN)"
	go build -trimpath -o "$(BIN)/wireway" ./cmd/wireway
	cd server && go build -trimpath -o "$(BIN)/wireway-server" ./cmd/wireway-server

check:
	go run ./cmd/wireway check --static examples/triggers/

vet:
	go vet ./...
	cd server && go vet ./...

test:
	go test -count=1 ./...
	cd server && go test -count=1 ./...

integration:
	@test -n "$$WIREWAY_TEST_DATABASE_URL" || (echo 'Set WIREWAY_TEST_DATABASE_URL to a PostgreSQL test database URL' >&2; exit 1)
	cd server && go test -count=1 -v ./internal

verify: vet check
	@test -n "$$WIREWAY_TEST_DATABASE_URL" || (echo 'Set WIREWAY_TEST_DATABASE_URL to include the server tests' >&2; exit 1)
	$(MAKE) test
