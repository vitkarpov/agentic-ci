BINARY  := control-plane
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

.PHONY: build test run clean cover

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) ./cmd/$(BINARY)

test:
	go test -race -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

cover: test
	go tool cover -html=coverage.out

run: build
	GITHUB_WEBHOOK_SECRET=secret ./$(BIN_DIR)/$(BINARY)

clean:
	rm -rf $(BIN_DIR)
	rm -f coverage.out
