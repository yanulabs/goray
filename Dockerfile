FROM --platform=$BUILDPLATFORM golang:1.27.5 AS build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG REVISION=
ARG BUILD_DATE=

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 \
    GOOS="${TARGETOS:-linux}" \
    GOARCH="${TARGETARCH:-$(go env GOARCH)}" \
    go build -trimpath -buildvcs=false \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${REVISION} -X main.buildDate=${BUILD_DATE}" \
      -o /out/goray ./cmd/goray

FROM golang:1.27.5 AS runtime

ARG VERSION=dev
ARG REVISION=
ARG BUILD_DATE=

LABEL org.opencontainers.image.title="goray" \
      org.opencontainers.image.description="Static semantic indexer, MCP stdio + streamable-HTTP server, and offline architecture reporter for Go modules" \
      org.opencontainers.image.source="https://github.com/yanulabs/goray" \
      org.opencontainers.image.url="https://github.com/yanulabs/goray" \
      org.opencontainers.image.documentation="https://github.com/yanulabs/goray#readme" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.created="${BUILD_DATE}"

# The golang runtime image provides the target-architecture Go toolchain and
# git that goray shells out to for package loading and git-backed analysis.
# Add a non-root user matching distroless's nonroot UID/GID, and trust the
# documented /workspace mount so git works on host-owned bind mounts.
RUN groupadd --gid 65532 nonroot \
    && useradd --uid 65532 --gid 65532 --no-create-home --home-dir /tmp --shell /usr/sbin/nologin nonroot \
    && git config --system --add safe.directory /workspace

# Keep caches writable for the non-root user under /tmp. GOTOOLCHAIN=local
# prevents implicit toolchain downloads; override it at runtime if needed.
ENV HOME=/tmp \
    GOPATH=/tmp/go \
    GOCACHE=/tmp/go-build \
    GOMODCACHE=/tmp/go/pkg/mod \
    GOTOOLCHAIN=local \
    XDG_CACHE_HOME=/tmp/goray-cache

COPY --from=build /out/goray /usr/local/bin/goray

USER nonroot:nonroot

ENTRYPOINT ["/usr/local/bin/goray"]
