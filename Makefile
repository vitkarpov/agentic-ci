BINARY  := control-plane
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

DATABASE_URL ?= postgres://agentic:agentic@localhost:5432/agentic_ci?sslmode=disable

export GOOSE_DRIVER=postgres
export GOOSE_DBSTRING=$(DATABASE_URL)
export GOOSE_MIGRATION_DIR=migrations

KIND_CLUSTER := agentic-ci
WORKER_IMAGE ?= agentic-ci-worker:dev

.PHONY: build build-worker test test-integration run run-memory clean cover lint fmt \
	db-up db-down db-reset psql \
	migrate migrate-down migrate-status migrate-new \
	worker-image worker-load k8s-apply run-k8s

build:
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) ./cmd/$(BINARY)

build-worker:
	go build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/worker ./cmd/worker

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

worker-image:
	docker build -f deploy/worker/Dockerfile --build-arg VERSION=$(VERSION) -t $(WORKER_IMAGE) .

# kind nodes have their own containerd: an image built on the host is not
# there until loaded.
worker-load: worker-image
	kind load docker-image --name $(KIND_CLUSTER) $(WORKER_IMAGE)

# Namespaces, quota, service accounts, RBAC and admission policies for the
# checks.
k8s-apply:
	kubectl apply -f deploy/k8s/runs.yaml -f deploy/k8s/policy.yaml

# Runs as Jobs in the current kubectl context, with your own credentials,
# runs in Postgres. Workers report to the control plane on this machine:
# CONTROL_PLANE_URL defaults to host.docker.internal:8080.
RUN_TOKEN_KEY ?= dev-run-token-key-not-a-secret
run-k8s: build k8s-apply db-up migrate
	GITHUB_WEBHOOK_SECRET=secret STORE=postgres DATABASE_URL='$(DATABASE_URL)' \
		EXECUTOR=kubernetes WORKER_IMAGE=$(WORKER_IMAGE) RUN_TOKEN_KEY=$(RUN_TOKEN_KEY) \
		./$(BIN_DIR)/$(BINARY)

clean:
	rm -rf $(BIN_DIR)
	rm -f coverage.out
