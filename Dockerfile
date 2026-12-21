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

FROM gcr.io/distroless/static-debian12:nonroot AS runtime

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

# Keep cache paths writable for the non-root user and for a Go toolchain
# mounted at /usr/local/go when analyzing Go modules.
ENV HOME=/tmp \
    XDG_CACHE_HOME=/tmp/goray-cache \
    PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

COPY --from=build /out/goray /usr/local/bin/goray

USER nonroot:nonroot

ENTRYPOINT ["/usr/local/bin/goray"]
