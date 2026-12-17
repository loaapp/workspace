#!/bin/sh
# Prints the header a Workspace daemon asks of a caller, as JSON, from the
# file that holds the workspace's token. It is for a client that can run a
# command to get its headers (Claude Code's `headersHelper`), so that the
# token is written in no configuration and passed on no command line.
#
#   mcp-headers.sh <the token's file>
#
# The token is printed to whoever runs this, as it must be: run it only as
# a client's helper.
set -eu
[ $# -eq 1 ] || { echo "usage: $0 <the token's file>" >&2; exit 2; }
[ -r "$1" ] || { echo "no token's file to read at $1" >&2; exit 2; }
token="$(tr -d '\r\n' < "$1")"
case "$token" in
  ''|*[!A-Za-z0-9._~+/=-]*) echo "the file at $1 does not hold a token on one line" >&2; exit 2 ;;
esac
printf '{"Authorization": "Bearer %s"}\n' "$token"
