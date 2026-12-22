# The Workspace daemon in a Docker container (deploy/docker/README.md,
# docs/notes/2026-12-15-report-docker-spike.md). Build from the repository's root with
# deploy/docker/build.sh, which stamps the daemon with the version it is built from (a build
# without it is refused: a daemon that says "dev" is refused by a node that requires its version).
#
# The image's own architecture is the Docker host's (linux/arm64 on Apple
# silicon); add --platform linux/amd64 for the other.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG WORKSPACE_VERSION
ARG WORKSPACE_COMMIT
ARG WORKSPACE_DATE
RUN test -n "$WORKSPACE_VERSION" -a -n "$WORKSPACE_COMMIT" -a -n "$WORKSPACE_DATE" \
 || { echo "build with deploy/docker/build.sh: the daemon is stamped with its version (--build-arg WORKSPACE_VERSION, WORKSPACE_COMMIT, WORKSPACE_DATE from scripts/stamp.sh)" >&2; exit 1; } \
 && CGO_ENABLED=0 go build -trimpath -ldflags "$(bash scripts/ldflags.sh "$WORKSPACE_VERSION" "$WORKSPACE_COMMIT" "$WORKSPACE_DATE")" -o /out/workspace ./cmd/workspace

FROM ubuntu:24.04

RUN apt-get update \
 && apt-get install -y --no-install-recommends git bash bubblewrap ca-certificates curl util-linux \
 && rm -rf /var/lib/apt/lists/*

# Ubuntu 24.04 has a user at uid 1000 already (ubuntu): the daemon's is its own.
RUN userdel -r ubuntu 2>/dev/null || true \
 && groupadd --gid 1000 workspace \
 && useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash workspace

COPY --from=build /out/workspace /usr/local/bin/workspace

# Everything the daemon writes is the workspace user's, so the image runs the
# same as uid 1000 (--user 1000:1000) as it does as root.
RUN install -d -m 0755 -o root -g root /etc/workspace \
 && install -d -m 0700 -o workspace -g workspace /var/lib/workspace /srv/workspace
COPY --chmod=0644 deploy/docker/workspace.yaml /etc/workspace/workspace.yaml
COPY --chmod=0644 deploy/docker/workspace.setup.yaml /etc/workspace/workspace.setup.yaml
COPY --chmod=0755 deploy/docker/start.sh /usr/local/bin/start.sh

ENTRYPOINT ["/usr/local/bin/start.sh"]
