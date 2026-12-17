#!/usr/bin/env bash
# Serves the calculator over HTTP on port 8765, after a few seconds of
# starting up, as a development server does.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
echo "starting"
sleep 3
echo "ready on 8765"
exec python3 -u -m http.server 8765 --bind 127.0.0.1 --directory "$here"
