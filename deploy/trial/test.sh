#!/usr/bin/env bash
# The tests. `./test.sh quick` runs in a moment; `./test.sh` also runs the
# slow suite, which takes about three minutes, as a real one might.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
failed=0
check() {
  local want="$1"; shift
  local got; got="$("$@" 2>&1)"
  if [ "$got" = "$want" ]; then echo "ok    $*"; else echo "FAIL  $*: got '$got', want '$want'"; failed=1; fi
}
check "sum: 5" "$here/calc.sh" add 2 3
check "sum: 0" "$here/calc.sh" add 0 0
check "product: 6" "$here/calc.sh" multiply 2 3
if [ "${1:-}" != "quick" ]; then
  echo "the slow suite: 18 rounds of 10 seconds"
  for round in $(seq 1 18); do
    sleep 10
    check "product: $((round * round))" "$here/calc.sh" multiply "$round" "$round"
  done
fi
[ "$failed" = 0 ] && echo "all tests passed" || echo "some tests failed"
exit "$failed"
