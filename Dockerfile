# Build:  docker build --build-arg VERSION=$(git rev-parse --short=12 HEAD) -t schematic .
# Run:    docker run -p 127.0.0.1:8080:8080 -p 127.0.0.1:8081:8081 -v schematic-data:/data schematic
#
# Stage 1 builds the WASM UI with gogio and precompresses it (.br, .gz).
# Stage 2 embeds it in a static server binary (webui/dist is excluded by
# .dockerignore, so a build can never ship the placeholder page by accident).
# Stage 3 warms the Go build cache for code nodes (decision #41): the image
# bundles the official Go toolchain, and code nodes compile to wasip1 and run
# in-process with wazero. The final image holds the binary, the toolchain and
# the warmed cache; the first user edit then builds in about a quarter of a
# second instead of compiling the standard library first.

ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS ui
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go run gioui.org/cmd/gogio@v0.10.3 -target js -name schematic -ldflags="-s -w" -o /out/ui ./ui \
 && go run ./tools/compress /out/ui

FROM golang:${GO_VERSION} AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
COPY --from=ui /out/ui ./webui/dist
ARG VERSION=
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/schematic ./cmd/schematic \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/healthcheck ./tools/healthcheck \
 && mkdir -p /out/data

# The toolchain is this stage's Go, trimmed to what a wasip1 build needs. The
# cache is warmed with the server's own build code, so keys match at run time.
FROM server AS toolchain
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/codewarm ./tools/codewarm
RUN /out/codewarm -go /usr/local/go/bin/go -gocache /gocache \
 && rm -rf /usr/local/go/test /usr/local/go/doc /usr/local/go/misc /usr/local/go/api

# Everything the server writes is under /data (docs/install.md): the model,
# app SQLite per environment, pre-promote snapshots, the history git
# (/data/history), secret.key and schematic.lock. Mount a volume there. 8080
# is the editor and API, 8081 the served system (SCHEMATIC_APPS_ADDR). The
# image has no shell, so the health check is a static Go binary that asks
# /api/health on the SCHEMATIC_ADDR port.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=server /out/schematic /schematic
COPY --from=server /out/healthcheck /healthcheck
COPY --from=server --chown=65532:65532 /out/data /data
COPY --from=toolchain /usr/local/go /usr/local/go
COPY --from=toolchain --chown=65532:65532 /gocache /gocache
ENV SCHEMATIC_DATA=/data \
    SCHEMATIC_ADDR=:8080 \
    SCHEMATIC_GO=/usr/local/go/bin/go \
    SCHEMATIC_GOCACHE=/gocache
VOLUME /data
EXPOSE 8080 8081
USER 65532:65532
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 CMD ["/healthcheck"]
ENTRYPOINT ["/schematic"]
