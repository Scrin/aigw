# syntax=docker/dockerfile:1

# The web UI is plain files, so it's built once, on the builder's own platform, for every architecture. Node's version
# is web/.nvmrc's.
FROM --platform=$BUILDPLATFORM node:26.12.1-trixie-slim@sha256:94816674c62774da0d099a947bf4613b9e1972a2733abd0d0cd80e795f8411d0 AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY web ./
# The build type-checks the tests too, which load the golden events the Go tests write.
COPY internal/live/testdata /src/internal/live/testdata
COPY internal/webapi/testdata /src/internal/webapi/testdata
RUN npm run build

# The build runs on the builder's own platform and cross-compiles, so arm64 images build fast without emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG REVISION=
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
# The third-party notices: Go and its modules, then the web UI's packages, as `aigw version --notices` prints them.
RUN mkdir -p /out && cat internal/notices/third-party-notices.txt internal/webui/third-party-notices.txt > /out/third-party-notices.txt
# An empty directory for the store (docs/store.md), so a volume mounted there is writable by aigw's user.
RUN mkdir -p /out/store
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -tags embed \
    -ldflags="-s -w -X github.com/Scrin/aigw/internal/version.Version=${VERSION} -X github.com/Scrin/aigw/internal/version.Revision=${REVISION}" \
    -o /out/aigw ./cmd/aigw

# Static, nonroot (UID 65532), no shell; it carries a CA bundle and tzdata.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:18f4cc26c9ffa7f20a359298be7deadac5c607c8e03a02b8119f1a5fc2f82c99
LABEL org.opencontainers.image.licenses="GPL-3.0-or-later"
COPY LICENSE /usr/share/doc/aigw/LICENSE
COPY --from=build /out/third-party-notices.txt /usr/share/doc/aigw/third-party-notices.txt
COPY --from=build /out/aigw /usr/bin/aigw
COPY --from=build --chown=65532:65532 /out/store /var/lib/aigw
USER 65532:65532
WORKDIR /etc/aigw
EXPOSE 8080
ENTRYPOINT ["/usr/bin/aigw"]
CMD ["serve", "--config", "/etc/aigw/aigw.yaml"]
