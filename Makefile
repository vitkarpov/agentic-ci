BINARY  := control-plane
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

DATABASE_URL ?= postgres://agentic:agentic@localhost:5432/agentic_ci?sslmode=disable

export GOOSE_DRIVER=postgres
export GOOSE_DBSTRING=$(DATABASE_URL)
export GOOSE_MIGRATION_DIR=migrations

KIND_CLUSTER := agentic-ci
REGISTRY_NAME := agentic-ci-registry
REGISTRY := localhost:5001
WORKER_REPO := $(REGISTRY)/agentic-ci-worker
CONTROL_PLANE_REPO := $(REGISTRY)/agentic-ci-control-plane
# Tags are for people; what runs is pinned by digest (see push-image).
IMAGE_TAG ?= $(subst +,-,$(VERSION))
# Digest references of the last push, one file per image.
IMAGES_DIR := $(BIN_DIR)/images
# Empty: the last pushed worker, $(IMAGES_DIR)/worker.
WORKER_IMAGE ?=

CHART := deploy/helm/agentic-ci
HELM_RELEASE := agentic-ci
HELM_NAMESPACE := agentic-ci
# Recipe snippet: --set-string flags for an image from its $(IMAGES_DIR) file.
# $(call image-values,<values key>,<image name>)
image-values = ref=$$(cat $(IMAGES_DIR)/$(2)) && \
	set -- "$$@" --set-string $(1).repository="$${ref%@*}" --set-string $(1).digest="$${ref\#*@}"

.PHONY: build build-worker test test-integration run run-memory clean cover lint fmt \
	db-up db-down db-reset psql \
	migrate migrate-down migrate-status migrate-new \
	cluster-up cluster-down images worker-push control-plane-push \
	k8s-apply run-k8s helm-lint deploy undeploy port-forward e2e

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

# kind cluster + local registry at $(REGISTRY). Idempotent.
cluster-up:
	KIND_CLUSTER=$(KIND_CLUSTER) REGISTRY_NAME=$(REGISTRY_NAME) \
		REGISTRY_PORT=$(lastword $(subst :, ,$(REGISTRY))) deploy/kind/cluster-up.sh

# Everything in the cluster goes with it; so do the registry and its images.
cluster-down:
	kind delete cluster --name $(KIND_CLUSTER)
	docker rm -f $(REGISTRY_NAME) >/dev/null 2>&1 || true
	rm -rf $(IMAGES_DIR)

# push-image,<name>,<repo>,<dockerfile>: build, push, and record the
# repo@sha256:... reference in $(IMAGES_DIR)/<name>. A tag can be pushed
# again with other contents (dirty tree, same VERSION) and nodes keep the
# old one under IfNotPresent; a digest names exactly one image.
define push-image
	docker build -f $(3) --build-arg VERSION=$(VERSION) -t $(2):$(IMAGE_TAG) .
	@mkdir -p $(IMAGES_DIR)
	@digest=$$(docker push $(2):$(IMAGE_TAG) | tee /dev/stderr | sed -n 's/.*digest: \(sha256:[0-9a-f]*\).*/\1/p'); \
		test -n "$$digest" || { echo "no digest in docker push output" >&2; exit 1; }; \
		echo "$(2)@$$digest" > $(IMAGES_DIR)/$(1); \
		echo "$(1): $(2)@$$digest"
endef

images: worker-push control-plane-push

worker-push:
	$(call push-image,worker,$(WORKER_REPO),deploy/worker/Dockerfile)

control-plane-push:
	$(call push-image,control-plane,$(CONTROL_PLANE_REPO),deploy/control-plane/Dockerfile)

helm-lint:
	helm lint --strict $(CHART)

# The whole system into the current kubectl context (make cluster-up first):
# control plane, Postgres, the runs namespace with RBAC and policies. Images
# by digest: nothing changed, nothing restarts; run it again and it's a
# no-op.
deploy: images
	@set --; $(call image-values,controlPlane.image,control-plane) && \
		$(call image-values,worker.image,worker) && \
		set -x && helm upgrade --install $(HELM_RELEASE) $(CHART) \
			--namespace $(HELM_NAMESPACE) --create-namespace \
			--wait --timeout 5m "$$@"

# Postgres' volume stays (StatefulSet PVCs aren't deleted with the release).
undeploy:
	helm uninstall $(HELM_RELEASE) --namespace $(HELM_NAMESPACE) --wait

port-forward:
	kubectl -n $(HELM_NAMESPACE) port-forward svc/$(HELM_RELEASE)-control-plane 8080:80

# A signed webhook through the Service, a real Job, a succeeded run. Against
# the current context: make cluster-up deploy first.
e2e:
	deploy/e2e/e2e.sh

# Only the runs namespace, RBAC and policies, for the control plane on this
# machine (run-k8s). Same release as deploy: switching between the two
# removes the other's control plane, so two never dispatch at once.
k8s-apply:
	helm upgrade --install $(HELM_RELEASE) $(CHART) \
		--namespace $(HELM_NAMESPACE) --create-namespace --wait \
		--set controlPlane.enabled=false --set runs.networkPolicy.enabled=false

# Runs as Jobs in the current kubectl context, with your own credentials,
# runs in Postgres. Workers report to the control plane on this machine:
# CONTROL_PLANE_URL defaults to host.docker.internal:8080.
RUN_TOKEN_KEY ?= dev-run-token-key-not-a-secret
run-k8s: build $(if $(WORKER_IMAGE),,worker-push) k8s-apply db-up migrate
	GITHUB_WEBHOOK_SECRET=secret STORE=postgres DATABASE_URL='$(DATABASE_URL)' \
		EXECUTOR=kubernetes WORKER_IMAGE="$(or $(WORKER_IMAGE),$$(cat $(IMAGES_DIR)/worker))" RUN_TOKEN_KEY=$(RUN_TOKEN_KEY) \
		./$(BIN_DIR)/$(BINARY)

clean:
	rm -rf $(BIN_DIR)
	rm -f coverage.out
