BINARY  := control-plane
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

DATABASE_URL ?= postgres://agentic:agentic@localhost:5432/agentic_ci?sslmode=disable

export GOOSE_DRIVER=postgres
export GOOSE_DBSTRING=$(DATABASE_URL)
export GOOSE_MIGRATION_DIR=migrations

.PHONY: build test test-integration run run-memory clean cover lint fmt \
	db-up db-down db-reset psql \
	migrate migrate-down migrate-status migrate-new

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) ./cmd/$(BINARY)

# Unit tests: no Docker, no database.
test:
	go test -race -count=1 ./...

# Also the integration tests (build tag integration): Postgres in a
# container started by testcontainers, not the docker compose one.
test-integration:
	go test -race -count=1 -tags integration -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

cover: test-integration
	go tool cover -html=coverage.out

run: build db-up migrate
	GITHUB_WEBHOOK_SECRET=secret STORE=postgres DATABASE_URL='$(DATABASE_URL)' ./$(BIN_DIR)/$(BINARY)

run-memory: build
	GITHUB_WEBHOOK_SECRET=secret STORE=memory ./$(BIN_DIR)/$(BINARY)

lint:
	golangci-lint run ./...

fmt:
	golangci-lint fmt ./...

db-up:
	docker compose up -d --wait postgres

db-down:
	docker compose down

db-reset:
	docker compose down -v

psql:
	docker compose exec postgres psql -U agentic -d agentic_ci

migrate:
	go tool goose up

migrate-down:
	go tool goose down

migrate-status:
	go tool goose status

migrate-new:
	$(if $(name),,$(error usage: make migrate-new name=<name>))
	go tool goose -s create $(name) sql

clean:
	rm -rf $(BIN_DIR)
	rm -f coverage.out
