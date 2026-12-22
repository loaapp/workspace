# The Workspace daemon for Amazon Bedrock AgentCore Runtime
# (deploy/agentcore/README.md, docs/agentcore.md). AgentCore's default is
# ARM64 (Graviton), so the image is linux/arm64. Build from the repository's
# root:
#
#   deploy/agentcore/build.sh                       # with the Rust toolchain
#   deploy/agentcore/build.sh --toolchain none      # lean: no Rust
#
# or, by hand:
#
#   docker buildx build --platform linux/arm64 --load \
#     -f deploy/agentcore/Dockerfile -t workspace-agentcore:dev .
#
# TOOLCHAIN is `rust` (a pinned stable Rust with cargo, a C toolchain and the
# usual build tools) or `none` (git and what the daemon needs, and nothing to
# build with).
ARG TOOLCHAIN=rust
ARG RUST_VERSION=1.100.1
# The SHA-256 of the installer tarball of that version, for each architecture
# (from static.rust-lang.org, pinned here so that a changed file is refused). A
# RUST_VERSION other than the default needs its two hashes given too.
ARG RUST_SHA256_ARM64=480fe52727ce7372f0b2597c24e462bb3f25d1dc534a05c3e003cf7254e69153
ARG RUST_SHA256_AMD64=cf0d1dc00dbccc0bc63ec0bdb3da8bafe3e969cb3fbfa36dc5e6205467a50fea

# The daemon is cross-compiled on the builder's own architecture, so building
# for arm64 on another machine needs no emulation for this stage.
# golang:1.27, by digest (the image index, which holds every architecture):
FROM --platform=$BUILDPLATFORM golang@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The daemon is stamped with the version it is built from, as the release workflow stamps a release
# binary (scripts/ldflags.sh): deploy/agentcore/build.sh passes it, and a build that does not is refused,
# since a daemon that says "dev" is refused by a node that requires its version.
ARG WORKSPACE_VERSION
ARG WORKSPACE_COMMIT
ARG WORKSPACE_DATE
RUN test -n "$WORKSPACE_VERSION" -a -n "$WORKSPACE_COMMIT" -a -n "$WORKSPACE_DATE" \
 || { echo "build with deploy/agentcore/build.sh: the daemon is stamped with its version (--build-arg WORKSPACE_VERSION, WORKSPACE_COMMIT, WORKSPACE_DATE from scripts/stamp.sh)" >&2; exit 1; } \
 && CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags "$(bash scripts/ldflags.sh "$WORKSPACE_VERSION" "$WORKSPACE_COMMIT" "$WORKSPACE_DATE")" -o /out/workspace ./cmd/workspace

# ubuntu:24.04, by digest (the image index):
FROM ubuntu@sha256:b70dd3c4c01054b2d52f59986b17a9b070612a0a8eee1bc8a8dde885bd120e18 AS base
ARG TARGETARCH

RUN apt-get update \
 && apt-get install -y --no-install-recommends git bash bubblewrap ca-certificates curl util-linux \
 && rm -rf /var/lib/apt/lists/*

# Ubuntu 24.04 has a user at uid 1000 already (ubuntu): the daemon's is its own.
RUN userdel -r ubuntu 2>/dev/null || true \
 && groupadd --gid 1000 workspace \
 && useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash workspace

# The toolchain stages: `none` adds nothing, `rust` adds what a Rust workspace
# builds with. The stage that follows is chosen by TOOLCHAIN.
FROM base AS toolchain-none

FROM base AS toolchain-rust
ARG TARGETARCH
ARG RUST_VERSION
ARG RUST_SHA256_ARM64
ARG RUST_SHA256_AMD64
# The C toolchain, and what crates commonly link against or generate code
# with: pkg-config, OpenSSL's headers, protoc, cmake.
RUN apt-get update \
 && apt-get install -y --no-install-recommends build-essential pkg-config libssl-dev protobuf-compiler cmake xz-utils \
 && rm -rf /var/lib/apt/lists/*
# Rust from its standalone installer, at a version: no rustup, so nothing
# updates itself and no command needs a writable toolchain directory. It is
# owned by root and read-only to every command; cargo's registry and caches
# go in the command's home, which the engine gives it.
RUN case "$TARGETARCH" in arm64) triple=aarch64-unknown-linux-gnu; sha=$RUST_SHA256_ARM64 ;; amd64) triple=x86_64-unknown-linux-gnu; sha=$RUST_SHA256_AMD64 ;; *) echo "no Rust for $TARGETARCH" >&2; exit 1 ;; esac \
 && name="rust-${RUST_VERSION}-${triple}" \
 && curl -fsSL "https://static.rust-lang.org/dist/${name}.tar.xz" -o "/tmp/${name}.tar.xz" \
 && echo "${sha}  /tmp/${name}.tar.xz" | sha256sum -c - \
 && tar -C /tmp -xJf "/tmp/${name}.tar.xz" \
 && "/tmp/${name}/install.sh" --prefix=/opt/rust --components=rustc,cargo,rust-std-${triple},rustfmt-preview,clippy-preview --disable-ldconfig \
 && rm -rf "/tmp/${name}" "/tmp/${name}.tar.xz" \
 && /opt/rust/bin/rustc --version && /opt/rust/bin/cargo --version

FROM toolchain-${TOOLCHAIN} AS final
COPY --from=build /out/workspace /usr/local/bin/workspace

RUN install -d -m 0750 -o root -g workspace /etc/workspace /etc/workspace/config \
 && install -d -m 0700 -o workspace -g workspace /var/lib/workspace /srv/workspace
COPY --chown=root:workspace --chmod=0640 deploy/agentcore/workspace.yaml /etc/workspace/config/workspace.yaml
COPY --chown=root:workspace --chmod=0640 deploy/agentcore/workspace.setup.yaml /etc/workspace/config/workspace.setup.yaml

COPY --chmod=0755 deploy/agentcore/start.sh /usr/local/bin/start.sh

# What the image holds, for whoever has to say what was in it: the packages
# apt installed, at the versions it chose on the day of the build. The apt
# packages are not pinned, so a build is not bit-for-bit reproducible
# (docs/agentcore.md).
RUN install -d -m 0755 /usr/share/workspace-image \
 && dpkg-query -W -f='${binary:Package} ${Version}\n' > /usr/share/workspace-image/packages.txt \
 && { /opt/rust/bin/rustc --version 2>/dev/null || true; } > /usr/share/workspace-image/toolchain.txt

EXPOSE 8000
ENTRYPOINT ["/usr/local/bin/start.sh"]
