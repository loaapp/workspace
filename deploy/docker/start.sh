#!/bin/bash
# The entrypoint of the Docker deployment. It runs as root or as uid 1000.
#
#   WORKSPACE_TOKEN_HASH   the SHA-256 of the connection token, in hex (required)
#   WORKSPACE_SETUP        first_call: place no repository here. The root is left empty and the
#                          daemon takes its workspace from the embedder's first call,
#                          PUT /control/setup (docs/serve.md, "Setup at first use")
#
# It logs what it did and never a value. No network is used: the workspace is a
# repository made here with one commit, unless the volume at /srv/workspace has one
# (or WORKSPACE_SETUP is first_call, when there is none until the first call).
set -u
log() { echo "START $*"; }
fail() { echo "START $*" >&2; exit 1; }

cfg=/etc/workspace/workspace.yaml
app=/srv/workspace/app
setup=${WORKSPACE_SETUP:-}
case "$setup" in
  "") ;;
  first_call) cfg=/etc/workspace/workspace.setup.yaml ;;
  *) fail "WORKSPACE_SETUP is neither unset nor first_call" ;;
esac
# a variable that would have placed something is not silently ignored
if [ "$setup" = first_call ]; then
  for v in WORKSPACE_REMOTE WORKSPACE_BRANCH WORKSPACE_GIT_SECRET; do
    [ -z "${!v:-}" ] || fail "$v is set, and WORKSPACE_SETUP=first_call places nothing here: the spec of the first call names the remote and the branch, and carries its own credential"
  done
fi
log "uid=$(id -u) caps=$(grep CapEff /proc/self/status | cut -f2) seccomp=$(grep '^Seccomp:' /proc/self/status | cut -f2) nonewprivs=$(grep NoNewPrivs /proc/self/status | cut -f2)"

if [ "$(id -u)" = 0 ]; then
  # a named volume arrives as root's
  chown workspace:workspace /var/lib/workspace /srv/workspace 2>/dev/null
  as_ws=(setpriv --reuid=1000 --regid=1000 --clear-groups --inh-caps=-all --bounding-set=-all env HOME=/home/workspace)
else
  as_ws=(env HOME=/home/workspace)
fi

[ -n "${WORKSPACE_TOKEN_HASH:-}" ] || fail "WORKSPACE_TOKEN_HASH is not set"
echo "$WORKSPACE_TOKEN_HASH" > /var/lib/workspace/token.sha256.new || fail "the token's hash could not be written"
chmod 0600 /var/lib/workspace/token.sha256.new
chown workspace:workspace /var/lib/workspace/token.sha256.new 2>/dev/null
mv /var/lib/workspace/token.sha256.new /var/lib/workspace/token.sha256
log "the connection token's hash is in place (not printed)"

if [ "$setup" = first_call ]; then
  # the root is the volume's own, empty, and the daemon places the workspace in it
  "${as_ws[@]}" mkdir -p "$app" || fail "the workspace's root could not be made"
  log "the workspace's root is left empty for the first call"
elif [ ! -d "$app/.git" ]; then
  "${as_ws[@]}" bash -c "mkdir -p $app && cd $app && git init -q -b main && git config user.name Workspace && git config user.email workspace@example.invalid \
    && printf 'hello from the workspace\n' > hello.txt && git add hello.txt && git commit -q -m 'the first commit'" || fail "the repository could not be made"
  log "a repository with one commit is made"
fi

log "starting the daemon"
exec "${as_ws[@]}" /usr/local/bin/workspace serve --config "$cfg"
