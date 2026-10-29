BINARY  := control-plane
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

DATABASE_URL ?= postgres://agentic:agentic@localhost:5432/agentic_ci?sslmode=disable

.PHONY: build test run clean cover lint fmt db-up db-down db-reset psql

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) ./cmd/$(BINARY)

test:
	go test -race -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

cover: test
	go tool cover -html=coverage.out

run: build
	GITHUB_WEBHOOK_SECRET=secret ./$(BIN_DIR)/$(BINARY)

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

clean:
	rm -rf $(BIN_DIR)
	rm -f coverage.out
