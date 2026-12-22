#!/bin/bash
# The linker flags that stamp the daemon with the version it is built from, in one place: the
# release workflow and every image build take them from here.
#
#   scripts/ldflags.sh <version> <commit> <date>
#
# The variables are main.version, main.commit and main.date in cmd/workspace. A build without
# them says "dev" (docs/serve.md).
set -euo pipefail
[ $# -eq 3 ] || { echo "usage: ldflags.sh <version> <commit> <date>" >&2; exit 2; }
for v in "$@"; do
  case "$v" in
    ""|*[!A-Za-z0-9._+-]*) echo "ldflags.sh: '$v' is not a version, a commit or a date: letters, digits and . _ + - only" >&2; exit 2 ;;
  esac
done
echo "-s -w -X main.version=$1 -X main.commit=$2 -X main.date=$3"
