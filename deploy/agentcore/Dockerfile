# The Workspace daemon for Amazon Bedrock AgentCore Runtime
# (deploy/agentcore/README.md). AgentCore runs Graviton only: build for
# linux/arm64.
#
#   docker buildx build --platform linux/arm64 -t <repository>:<tag> deploy/agentcore
#
# The `workspace` file beside this Dockerfile is the linux_arm64 binary of a
# release. The person building places it in the build context; it is not in
# the repository.
FROM ubuntu:24.04

RUN apt-get update \
 && apt-get install -y --no-install-recommends git bash bubblewrap ca-certificates curl util-linux unzip \
 && rm -rf /var/lib/apt/lists/*

# AWS CLI v2, which start.sh uses to read the two secrets.
RUN curl -fsSL "https://awscli.amazonaws.com/awscli-exe-linux-aarch64-2.37.9.zip" -o /tmp/awscliv2.zip \
 && unzip -q /tmp/awscliv2.zip -d /tmp \
 && /tmp/aws/install \
 && rm -rf /tmp/aws /tmp/awscliv2.zip

# Ubuntu 24.04 has a user at uid 1000 already (ubuntu): the daemon's is its own.
RUN userdel -r ubuntu 2>/dev/null || true \
 && groupadd --gid 1000 workspace \
 && useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash workspace

COPY workspace /usr/local/bin/workspace

RUN install -d -m 0750 -o root -g workspace /etc/workspace /etc/workspace/config \
 && install -d -m 0700 -o workspace -g workspace /var/lib/workspace /srv/workspace
COPY --chown=root:workspace --chmod=0640 workspace.yaml /etc/workspace/config/workspace.yaml
COPY --chown=root:workspace --chmod=0640 workspace.setup.yaml /etc/workspace/config/workspace.setup.yaml

COPY --chmod=0755 start.sh /usr/local/bin/start.sh

EXPOSE 8000
ENTRYPOINT ["/usr/local/bin/start.sh"]
