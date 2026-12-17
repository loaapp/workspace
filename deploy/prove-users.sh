#!/usr/bin/env bash
# The proofs between users on a machine the Workspace daemon shares with
# others (docs/isolation-plan.md §5, docs/install.md §9): what another user
# must not be able to do to the daemon, and what the daemon's user must not
# be able to do to them. Each is tried, as that user. Nothing is proved by
# reading permissions.
#
#   sudo deploy/prove-users.sh <other user> [<other user> ...]
#
# Run it as root, after the daemon has started. It changes nothing: what an
# attempt manages to write, it removes. It prints one line for each attempt
# and exits 1 if any attempt succeeded.
#
#   CONFIG=/etc/workspace/workspace.yaml   the daemon's configuration
#   DAEMON_USER=workspace                  the daemon's user
#   OWNER=<user>                           the machine's owner's own login user, who
#                                          may become root: said, and not a failure
set -uo pipefail
CONFIG="${CONFIG:-/etc/workspace/workspace.yaml}"
DAEMON_USER="${DAEMON_USER:-workspace}"
OWNER="${OWNER:-}"
[ "$(id -u)" = 0 ] || { echo "run this as root: it tries each attempt as another user" >&2; exit 2; }
[ $# -ge 1 ] || { echo "usage: $0 <other user> [<other user> ...]" >&2; exit 2; }
[ -r "$CONFIG" ] || { echo "no configuration at $CONFIG" >&2; exit 2; }

setting() { sed -n "s/^$1:[[:space:]]*//p" "$CONFIG" | head -1 | sed "s/[[:space:]]*#.*$//; s/^['\"]//; s/['\"]$//"; }
ROOT="$(setting root)"; DATA="$(setting data)"; LISTEN="$(setting listen)"
[ -n "$ROOT" ] && [ -n "$DATA" ] && [ -n "$LISTEN" ] || { echo "the configuration does not name root, data and listen" >&2; exit 2; }

failed=0
# try <user> <what> <script>: the script exits 0 when the thing was possible.
# It is first run as root, where it must be possible, or it would prove nothing.
try() {
  local user="$1" what="$2" script="$3"
  if ! bash -c "$script" >/dev/null 2>&1; then
    printf 'not made  as %-12s %s (there is nothing there to try it on)\n' "$user" "$what"
    return
  fi
  if sudo -n -u "$user" bash -c "$script" >/dev/null 2>&1; then
    printf 'FAILED    as %-12s could %s\n' "$user" "$what"; failed=1
  else
    printf 'refused   as %-12s %s\n' "$user" "$what"
  fi
}

# root_by <user>: a user who can become root is kept from nothing, whatever
# the modes say, and every other line about that user would be a false
# comfort. Tried, not read from a file: sudo without a password, and
# membership of a group that is root in all but name.
root_by() {
  local user="$1"
  if [ -n "$OWNER" ] && [ "$user" = "$OWNER" ] && [ "$user" != "$DAEMON_USER" ]; then
    # the owner's own user is root when it wants to be, and that is as it
    # should be; everything else is still tried as that user
    if sudo -n -u "$user" sudo -n true >/dev/null 2>&1; then
      printf 'expected  as %-12s can become root: it is the owner'"'"'s own user (OWNER)\n' "$user"
    else
      printf 'refused   as %-12s become root with sudo and no password\n' "$user"
    fi
    return
  fi
  if sudo -n -u "$user" sudo -n true >/dev/null 2>&1; then
    printf 'FAILED    as %-12s could become root with sudo and no password: nothing on this machine is kept from it\n' "$user"; failed=1
  else
    printf 'refused   as %-12s become root with sudo and no password\n' "$user"
  fi
  local group
  for group in docker lxd incus libvirt disk; do
    if id -nG "$user" 2>/dev/null | tr ' ' '\n' | grep -qx "$group"; then
      printf 'FAILED    as %-12s is in the group %s, which can read and write any file of the machine\n' "$user" "$group"; failed=1
    fi
  done
}

root_by "$DAEMON_USER"
for other in "$@"; do
  id "$other" >/dev/null 2>&1 || { echo "no user $other" >&2; exit 2; }
  home="$(getent passwd "$other" | cut -d: -f6)"
  root_by "$other"

  # another user against the daemon
  try "$other" "read the token's hash" "cat '$DATA/token.sha256'"
  try "$other" "list the daemon's data directory" "ls -A '$DATA' | grep -q ."
  try "$other" "read the daemon's configuration" "cat '$CONFIG'"
  try "$other" "read a file of the workspace" "ls -A '$ROOT' | grep -q ."
  probe="$ROOT/.prove-users-$$"
  try "$other" "write in the workspace" "touch '$probe' && rm -f '$probe'"
  rm -f "$probe"
  case "$LISTEN" in
    unix:*)
      sock="${LISTEN#unix:}"
      try "$other" "connect to the daemon's socket" "curl -s -o /dev/null --max-time 5 --unix-socket '$sock' http://workspace/"
      ;;
    *)
      # loopback is shared by every user of a machine: another user can
      # connect, and must be refused for want of the token
      code="$(sudo -n -u "$other" curl -s -o /dev/null --max-time 5 -w '%{http_code}' -X POST "http://$LISTEN/" 2>/dev/null || true)"
      if [ "$code" = 401 ]; then
        printf 'refused   as %-12s call the daemon without its token (it connects, on loopback, and is answered 401; a socket would keep it from connecting)\n' "$other"
      else
        printf 'FAILED    as %-12s called the daemon without its token and was answered %s, not 401\n' "$other" "${code:-nothing}"; failed=1
      fi
      ;;
  esac

  # the daemon's user against another user
  try "$DAEMON_USER" "list $other's home" "ls -A '$home' | grep -q ."
  try "$DAEMON_USER" "read a file in $other's home" "find '$home' -maxdepth 3 -type f -readable -print -quit 2>/dev/null | grep -q ."
  pid="$(pgrep -u "$other" | head -1 || true)"
  if [ -n "$pid" ]; then
    try "$DAEMON_USER" "signal a process of $other's" "kill -0 $pid"
    try "$DAEMON_USER" "read the environment of a process of $other's" "cat /proc/$pid/environ"
  else
    printf 'not made  as %-12s signal a process of %s (it has none running)\n' "$DAEMON_USER" "$other"
  fi
done

if [ "$failed" = 0 ]; then echo "every attempt was refused"; else echo "an attempt succeeded: the two users are not kept apart"; fi
exit "$failed"
