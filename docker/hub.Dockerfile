# syntax=docker/dockerfile:1.7
# Hub image: Node builds the SPA, Go embeds it, distroless runs it.
# Base images are pinned by digest; Dependabot keeps the digests fresh.

FROM --platform=$BUILDPLATFORM node:26-bookworm-slim@sha256:91800df00693b328158b9ed5ed77eb28d63afdba500fed37789eed57dc17e214 AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build
WORKDIR /src
ARG TARGETOS
ARG TARGETARCH
ENV CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd/ cmd/
COPY internal/ internal/
COPY --from=web /src/internal/ui/dist internal/ui/dist
# Declared where it is used: a build arg is part of the cache key of every
# RUN after it, and VERSION changes with every release.
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -tags ui -ldflags="-s -w -X main.version=${VERSION}" -o /out/agents-operator ./cmd/agents-operator

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=dev
LABEL org.opencontainers.image.title="agents-operator" \
      org.opencontainers.image.description="Mission control for AI coding agents on Kubernetes" \
      org.opencontainers.image.source="https://github.com/dseif0x/agents-operator" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/agents-operator /agents-operator
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/agents-operator"]
