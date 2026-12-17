#!/usr/bin/env bash
# A calculator of two functions, for the first sessions against a Workspace
# daemon. One of them is wrong.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
. "$here/lib/format.sh"
. "$here/lib/colour.sh"

add() { echo $(( $1 - $2 )); }
multiply() { echo $(( $1 * $2 )); }

case "${1:-}" in
  add)      format_result "sum" "$(add "$2" "$3")" ;;
  multiply) format_result "product" "$(multiply "$2" "$3")" ;;
  *)        echo "usage: calc.sh add|multiply <a> <b>" >&2; exit 2 ;;
esac
