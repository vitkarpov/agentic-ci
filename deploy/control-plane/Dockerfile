# syntax=docker/dockerfile:1
# Control plane image: make images (context is the repository root).

# Build stage on the runner's own platform, cross-compiling for the target:
# a multi-arch build doesn't run the Go compiler under QEMU.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
# internal/worker too: the API decodes worker.Result.
COPY cmd/control-plane/ cmd/control-plane/
COPY internal/ internal/
COPY migrations/ migrations/
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
        -o /out/control-plane ./cmd/control-plane

# A static binary that talks HTTP, Postgres and the API server: no shell, no
# package manager. CA certificates and a nonroot user (65532) are included.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/control-plane /control-plane
EXPOSE 8080
ENTRYPOINT ["/control-plane"]
