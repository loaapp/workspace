#!/bin/bash
# The container's entrypoint, run as root. It makes what the daemon needs, then
# starts the daemon as the workspace user, with no capability, no new
# privilege and none of the runtime's cloud credentials.
#
# AgentCore keeps a warm pool: it starts containers before a session claims
# them, so nothing that belongs to a session can be read here. The workspace is
# placed by the embedder's first call, PUT /control/setup (docs/serve.md,
# "Setup at first use"), which carries the remote, the branch and a credential
# made for that remote. Whether AgentCore forwards /control/* to the container
# has not been measured (docs/agentcore.md).
#
# It logs what it did and never a value. Every step is checked: a step that
# fails stops the entrypoint, and so the container, saying which.
#
# Environment:
#   WORKSPACE_TOKEN_HASH  the SHA-256 of the connection token, in lowercase hex
#                         (required). A hash is no credential, but it is the
#                         runtime's variable: every session of the runtime has it
#   WORKSPACE_SETUP       first_call (the default): the root is left empty and the
#                         first call places the workspace.
#                         local: a repository of one commit is made here, with no
#                         network and no secret, for trying the image
#
# The daemon needs no cloud credential: it is started with an empty
# environment (`env -i`) and a PATH and a HOME of its own, so none of what the
# runtime injects reaches it or a command it runs. What the runtime injects is
# the AWS SDKs' own credential variables: AWS_ACCESS_KEY_ID,
# AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN, AWS_CONTAINER_CREDENTIALS_RELATIVE_URI,
# AWS_CONTAINER_CREDENTIALS_FULL_URI, AWS_CONTAINER_AUTHORIZATION_TOKEN (and its
# _FILE), AWS_WEB_IDENTITY_TOKEN_FILE, AWS_ROLE_ARN, and AWS_REGION and the rest
# of the AWS_ family (source: the AWS SDKs' credential provider chain
# documentation; which of them AgentCore sets in a container is not verified
# here). An empty environment drops all of them and whatever else is named
# differently.
set -eu

log() { echo "START $*"; }
fail() { echo "START $*" >&2; exit 1; }

as_ws=(setpriv --reuid=1000 --regid=1000 --clear-groups --inh-caps=-all --bounding-set=-all --no-new-privs
       env -i HOME=/home/workspace PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin)
app=/srv/workspace/app
data=/var/lib/workspace

setup=${WORKSPACE_SETUP:-first_call}
case "$setup" in
  first_call) cfg=/etc/workspace/config/workspace.setup.yaml ;;
  local) cfg=/etc/workspace/config/workspace.yaml ;;
  *) fail "WORKSPACE_SETUP is neither first_call nor local" ;;
esac

# a variable of an earlier form of this image is refused, so that a deployer is not
# left believing something is placed or read from it
for v in WORKSPACE_REMOTE WORKSPACE_BRANCH WORKSPACE_GIT_SECRET WORKSPACE_TOKEN_HASH_SECRET; do
  [ -z "${!v:-}" ] || fail "$v is set, and this image reads and places nothing from it: the first call's spec carries the remote, the branch and a credential, and the token's hash is WORKSPACE_TOKEN_HASH"
done

hash=${WORKSPACE_TOKEN_HASH:-}
[ -n "$hash" ] || fail "WORKSPACE_TOKEN_HASH is not set"
case "$hash" in
  *[!0-9a-f]*) fail "WORKSPACE_TOKEN_HASH is not lowercase hex" ;;
esac
[ "${#hash}" -eq 64 ] || fail "WORKSPACE_TOKEN_HASH is not 64 hex characters"

# bwrap's --disable-userns writes /proc/sys/user/max_user_namespaces, and
# AgentCore mounts /proc/sys read-only. Where there is nothing to remount (a
# local Docker engine) it is said and the entrypoint goes on: the daemon's own
# proof of the confinement is what decides whether it may serve.
if mount -o remount,bind,rw /proc/sys 2>/dev/null; then
  log "/proc/sys made writable for bwrap's --disable-userns"
else
  log "/proc/sys could not be remounted (already writable, or not this runtime)"
fi

install -d -m 0700 -o workspace -g workspace "$app" || fail "the workspace's root could not be made"
install -d -m 0700 -o workspace -g workspace "$data" || fail "the daemon's data directory could not be made"

printf '%s\n' "$hash" > "$data/token.sha256.new" || fail "the connection token's hash could not be written"
chown workspace:workspace "$data/token.sha256.new" || fail "the token's hash could not be given to the workspace user"
chmod 0600 "$data/token.sha256.new" || fail "the token's hash could not be made private"
mv "$data/token.sha256.new" "$data/token.sha256" || fail "the token's hash could not be put in place"
log "the connection token's hash is in place (not printed)"

if [ "$setup" = local ]; then
  "${as_ws[@]}" git -C "$app" init -q -b main || fail "the repository could not be made"
  "${as_ws[@]}" git -C "$app" -c user.name=Workspace -c user.email=workspace@example.invalid commit -q --allow-empty -m "the first commit" \
    || fail "the first commit could not be made"
  log "a repository of one commit is made here"
else
  log "the workspace's root is left empty for the first call"
fi

log "starting the daemon"
exec "${as_ws[@]}" /usr/local/bin/workspace serve --config "$cfg"
