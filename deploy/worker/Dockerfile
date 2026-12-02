# syntax=docker/dockerfile:1
# Worker image: make worker-image (context is the repository root).

# Stage 1: build the worker binary. Only what it's built from is copied, so
# changes to the control plane don't invalidate the layers. It runs on the
# builder's own platform and cross-compiles for the target: a multi-arch
# build doesn't run the Go compiler under QEMU.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd/worker/ cmd/worker/
COPY internal/worker/ internal/worker/
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
        -o /out/worker ./cmd/worker

# Stage 2: what runs the checks. It needs go and git for the code under
# check, so it's golang, not distroless: the multi-stage gain is that our
# sources, module cache and build cache stay behind in stage 1.
FROM golang:1.27
# Not root: the code under check runs as this user.
RUN useradd --create-home --uid 10001 worker
COPY --from=build /out/worker /usr/local/bin/worker
USER 10001
WORKDIR /home/worker
ENTRYPOINT ["/usr/local/bin/worker"]
