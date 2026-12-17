#!/bin/bash
# The container's entrypoint, run as root. It makes what the daemon needs, then
# starts the daemon as the workspace user with no capabilities.
#
# This boot-time setup is the interim. AgentCore keeps a warm pool: it starts
# containers before a session claims them, so a secret set after the boot is
# not seen, and what is read here is read once for a container that may wait
# long for its session. With WORKSPACE_SETUP=first_call none of it is placed
# here: no remote, no push credential, no clone, no branch. The root is left
# empty and the daemon takes its workspace from the embedder's first call,
# PUT /control/setup (docs/serve.md, "Setup at first use"). Whether AgentCore
# forwards /control/* has not been measured.
#
# It logs what it did and never a value.
#
# Environment:
#   WORKSPACE_SETUP              first_call: place nothing here (see above)
#   WORKSPACE_REMOTE             the repository's https URL (required, but with first_call)
#   WORKSPACE_BRANCH             a branch to work on, made from the clone's (optional)
#   WORKSPACE_GIT_SECRET         Secrets Manager secret holding the push credential
#   WORKSPACE_TOKEN_HASH_SECRET  Secrets Manager secret holding the connection
#                                token's hash, as a binary secret
#   AWS_REGION                   set by AgentCore
set -u

log() { echo "START $*"; }
fail() { echo "START $*" >&2; exit 1; }

as_ws=(setpriv --reuid=1000 --regid=1000 --clear-groups --inh-caps=-all --bounding-set=-all env HOME=/home/workspace)
cfg=/etc/workspace/config/workspace.yaml
app=/srv/workspace/app
setup=${WORKSPACE_SETUP:-}
case "$setup" in
  "") ;;
  first_call) cfg=/etc/workspace/config/workspace.setup.yaml ;;
  *) fail "WORKSPACE_SETUP is neither unset nor first_call" ;;
esac
# a variable that would have placed something is not silently ignored
if [ "$setup" = first_call ]; then
  for v in WORKSPACE_REMOTE WORKSPACE_BRANCH WORKSPACE_GIT_SECRET; do
    [ -z "${!v:-}" ] || fail "$v is set, and WORKSPACE_SETUP=first_call places nothing here: the spec of the first call names the remote and the branch, and carries its own credential"
  done
fi

# bwrap's --disable-userns writes /proc/sys/user/max_user_namespaces, and
# AgentCore mounts /proc/sys read-only.
mount -o remount,bind,rw /proc/sys && log "/proc/sys made writable for bwrap's --disable-userns"

install -d -m 0700 -o workspace -g workspace /etc/workspace/secrets
install -d -m 0700 -o workspace -g workspace "$app"

if [ "$setup" != first_call ]; then
  [ -n "${WORKSPACE_REMOTE:-}" ] || fail "WORKSPACE_REMOTE is not set"
  case "$WORKSPACE_REMOTE" in
    https://*[\|\&\\\ ]*) fail "WORKSPACE_REMOTE has a character the configuration cannot take" ;;
    https://*) ;;
    *) fail "WORKSPACE_REMOTE is not an https URL" ;;
  esac
  # The configuration holds a placeholder for the remote; the file is the
  # daemon's, read-only to the workspace user, so it is rewritten here as root.
  sed -i "s|https://github.com/OWNER/REPOSITORY.git|$WORKSPACE_REMOTE|" "$cfg" && log "the remote is set in the configuration"
fi

region=${AWS_REGION:-}
[ -n "$region" ] || fail "AWS_REGION is not set"

if [ "$setup" != first_call ] && [ -n "${WORKSPACE_GIT_SECRET:-}" ]; then
  if aws secretsmanager get-secret-value --region "$region" --secret-id "$WORKSPACE_GIT_SECRET" \
       --query SecretString --output text 2>/dev/null \
     | "${as_ws[@]}" /usr/local/bin/workspace secret set git --from-file - --config "$cfg" >/dev/null 2>&1; then
    log "the push credential is set (not printed)"
  else
    fail "the push credential could not be read or set"
  fi
fi

if [ -n "${WORKSPACE_TOKEN_HASH_SECRET:-}" ]; then
  hash=/var/lib/workspace/token.sha256
  if aws secretsmanager get-secret-value --region "$region" --secret-id "$WORKSPACE_TOKEN_HASH_SECRET" \
       --query SecretBinary --output text 2>/dev/null | base64 -d > "$hash.new" \
     && [ -s "$hash.new" ]; then
    chown workspace:workspace "$hash.new"
    chmod 0600 "$hash.new"
    mv "$hash.new" "$hash"
    log "the connection token's hash is in place (not printed)"
  else
    rm -f "$hash.new"
    fail "the connection token's hash could not be read"
  fi
fi

if [ "$setup" = first_call ]; then
  log "the workspace's root is left empty for the first call"
else
  # The credential helper reads the secret file, so no token is in .git/config.
  "${as_ws[@]}" git -c credential.helper= \
      -c 'credential.helper=!f() { echo username=x-access-token; printf "password=%s\n" "$(cat /etc/workspace/secrets/git)"; }; f' \
      clone -q "$WORKSPACE_REMOTE" "$app" || fail "the repository could not be cloned"
  log "the repository is cloned"

  if [ -n "${WORKSPACE_BRANCH:-}" ]; then
    "${as_ws[@]}" git -C "$app" checkout -q -B "$WORKSPACE_BRANCH" || fail "the branch could not be made"
    log "the work is on a branch of its own"
  fi
fi

log "starting the daemon"
exec "${as_ws[@]}" /usr/local/bin/workspace serve --config "$cfg"
