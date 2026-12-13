# syntax=docker/dockerfile:1.7
# Runner image: agent-runner (under tini as PID 1) plus the agent CLIs.
# Built for linux/amd64 and linux/arm64. Base images pinned by digest.

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm@sha256:a688600ca24f8a4d3ca77f95b0dd40704a9fc787c826660eb7ba0b641b8b175d AS build
WORKDIR /src
ARG TARGETOS
ARG TARGETARCH
ENV CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd/ cmd/
COPY internal/ internal/
# Declared where it is used: a build arg is part of the cache key of every
# RUN after it, and VERSION changes with every release.
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -ldflags="-s -w -X main.version=${VERSION}" -o /out/agent-runner ./cmd/agent-runner

FROM debian:bookworm-slim@sha256:734a72b3d6142a71993b4bc580ca01d8ca687f77a2c422d96a961d3376b179bc
ARG TARGETARCH
# Pinned tool versions. Bump via build args or Dependabot-driven PRs.
ARG NODE_VERSION=22.22.2

ENV DEBIAN_FRONTEND=noninteractive
# libsecret-1-0: npm packages built on keytar (MSAL's token cache, and with it
# MCP servers such as @azure-devops/mcp) load libsecret-1.so.0 when they start
# and exit at once without it, also when they never open a keyring. The agent
# cannot install it later: it is not root and the root filesystem is read-only.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl git openssh-client ripgrep tmux jq tini xz-utils procps less \
      python3 build-essential locales libsecret-1-0 \
 && sed -i 's/^# *C.UTF-8/C.UTF-8/' /etc/locale.gen && locale-gen \
 && rm -rf /var/lib/apt/lists/*

# GitHub CLI from GitHub's apt repository (amd64 and arm64).
RUN mkdir -p -m 755 /etc/apt/keyrings \
 && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg \
 && chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg \
 && echo "deb [arch=${TARGETARCH} signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" > /etc/apt/sources.list.d/github-cli.list \
 && apt-get update && apt-get install -y --no-install-recommends gh && rm -rf /var/lib/apt/lists/* \
 && gh --version

# Node 22 LTS from nodejs.org, arch-aware.
RUN case "${TARGETARCH}" in amd64) NODE_ARCH=x64 ;; arm64) NODE_ARCH=arm64 ;; *) echo "unsupported arch ${TARGETARCH}" && exit 1 ;; esac \
 && curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${NODE_ARCH}.tar.xz" -o /tmp/node.tar.xz \
 && mkdir -p /opt/node && tar -xJf /tmp/node.tar.xz -C /opt/node --strip-components=1 && rm /tmp/node.tar.xz

# kubectl, for sessions that opt into the read-only runner ServiceAccount.
ARG KUBECTL_VERSION=1.37.1
RUN curl -fsSL "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl" -o /usr/local/bin/kubectl \
 && curl -fsSL "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl.sha256" -o /tmp/kubectl.sha256 \
 && echo "$(cat /tmp/kubectl.sha256)  /usr/local/bin/kubectl" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/kubectl && rm /tmp/kubectl.sha256 \
 && kubectl version --client

# Non-root user; HOME lives on the PVC.
RUN groupadd -g 1000 agent && useradd -m -u 1000 -g 1000 -s /bin/bash -d /workspace/home agent \
 && mkdir -p /workspace /opt/agents && chown -R 1000:1000 /workspace /opt/agents

ENV PATH=/opt/agents/bin:/opt/node/bin:/usr/local/bin:/usr/bin:/bin \
    NPM_CONFIG_PREFIX=/opt/agents \
    LANG=C.UTF-8 LC_ALL=C.UTF-8 \
    HOME=/workspace/home \
    WORKSPACE=/workspace

# Agent CLIs, installed as the agent user under /opt/agents. The release
# workflow passes the current version of each, so this layer comes from the
# cache until one of them has a new release; "latest" for local builds.
ARG CLAUDE_CODE_VERSION=latest
ARG OPENCODE_VERSION=latest
ARG CODEX_VERSION=latest
# billion-context: OpenCode's context compression when a session turns it on
# (cmd/agent-runner/opencode.go). Pinned here, not "latest": it sees every
# model request, and its own self-update is switched off at run time.
ARG BILLION_CONTEXT_VERSION=0.1.212
USER 1000:1000
RUN npm install -g --no-audit --no-fund \
      "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
      "opencode-ai@${OPENCODE_VERSION}" \
      "@openai/codex@${CODEX_VERSION}" \
      "billion-context@${BILLION_CONTEXT_VERSION}" \
 && npm cache clean --force \
 && claude --version && opencode --version && codex --version \
 && test -f /opt/agents/lib/node_modules/billion-context/dist/agent/opencode-native.js

COPY --from=build /out/agent-runner /usr/local/bin/agent-runner

# Last, so a new version only changes this metadata.
ARG VERSION=dev
LABEL org.opencontainers.image.title="agents-operator-runner" \
      org.opencontainers.image.description="Session pod image: agent CLIs under a PTY served over WebSocket" \
      org.opencontainers.image.source="https://github.com/dseif0x/agents-operator" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.licenses="MIT"

WORKDIR /workspace
EXPOSE 7681
# `agent-runner init` moves the runner-only secrets out of the environment
# before tini starts, so PID 1 does not carry them (cmd/agent-runner/private.go).
# tini reaps zombies and forwards signals; agent-runner forwards SIGTERM to the agent.
ENTRYPOINT ["/usr/local/bin/agent-runner", "init", "/usr/bin/tini", "--", "/usr/local/bin/agent-runner"]
