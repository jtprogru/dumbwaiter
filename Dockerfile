# syntax=docker/dockerfile:1

# Dependabot updates the pinned Go builder, including its CA bundle.
FROM --platform=$BUILDPLATFORM golang:1.27@sha256:205c7636d74e0ffbe3d007162df7d74f859f5a8c8322dfb9f907977686c126cf AS build
WORKDIR /src
COPY go.mod go.sum ./
# Keep modules in the exported layer: GitHub Actions does not restore cache mounts.
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG TARGETOS TARGETARCH
ARG VERSION=dev
RUN --network=none --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/dumbwaiter ./cmd/dumbwaiter

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/dumbwaiter /dumbwaiter
USER 65532:65532
EXPOSE 8080/tcp 8443/tcp 8443/udp 9090/tcp
ENTRYPOINT ["/dumbwaiter"]
CMD ["-config", "/etc/dumbwaiter/config.yaml"]
