# syntax=docker/dockerfile:1

# The build runs on the builder's own platform and cross-compiles, so arm64 images build fast without emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.4-trixie@sha256:b54b2639de8c1bfe538ec5ffc45f29b1932235ac5f6d63c059853646677112d9 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG REVISION=
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/Scrin/aigw/internal/version.Version=${VERSION} -X github.com/Scrin/aigw/internal/version.Revision=${REVISION}" \
    -o /out/aigw ./cmd/aigw

# Static, nonroot (UID 65532), no shell; it carries a CA bundle and tzdata.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:18f4cc26c9ffa7f20a359298be7deadac5c607c8e03a02b8119f1a5fc2f82c99
LABEL org.opencontainers.image.licenses="GPL-3.0-or-later"
COPY LICENSE /usr/share/doc/aigw/LICENSE
COPY internal/notices/third-party-notices.txt /usr/share/doc/aigw/third-party-notices.txt
COPY --from=build /out/aigw /usr/bin/aigw
USER 65532:65532
WORKDIR /etc/aigw
EXPOSE 8080
ENTRYPOINT ["/usr/bin/aigw"]
CMD ["serve", "--config", "/etc/aigw/aigw.yaml"]
