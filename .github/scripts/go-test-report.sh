#!/bin/bash
# Runs `go test` with -json and tells it as `go test` would without -v (each
# package's own lines, and the output of a test that failed or never
# finished), then names every test that was skipped, as warnings on the run:
# a case that skips by platform is seen, not silently counted as passed.
#   .github/scripts/go-test-report.sh <go test flags and packages>
set -uo pipefail
out="${RUNNER_TEMP:-/tmp}/go-test.json"

go test -json "$@" > "$out"
rc=$?

# a line that is not JSON is a build failure: print it as it is
grep -v '^{' "$out" || true

# each package's own lines (ok, FAIL, panics outside a test)
jq -R -r 'fromjson? | select(.Action == "output" and .Test == null) | .Output' "$out" | grep -v -E '^(PASS)?$' || true

# the whole output of every test that failed, or was running when its package failed
jq -R -r -s '
  [split("\n")[] | fromjson?] as $e
  | ([$e[] | select(.Test != null and .Action == "fail") | [.Package, .Test]] ) as $failed
  | ([$e[] | select(.Test != null and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | [.Package, .Test]]) as $ended
  | ([$e[] | select(.Test != null and .Action == "run") | [.Package, .Test]] - $ended) as $open
  | ($failed + $open) as $show
  | $e[] | select(.Action == "output" and .Test != null) | select([[.Package, .Test]] | inside($show)) | .Output
' "$out" | grep -v '^$' || true

# every skipped test, by name, and why when it said
skips="$(jq -R -r -s '
  [split("\n")[] | fromjson?] as $e
  | [$e[] | select(.Test != null and .Action == "skip") | [.Package, .Test]] as $skipped
  | $skipped[] as $s
  | ([$e[] | select(.Action == "output" and .Package == $s[0] and .Test == $s[1]) | .Output
      | select(test("^\\s+\\S+\\.go:[0-9]+: "))] | first // "" | sub("^\\s+"; "") | sub("\\n$"; "")) as $why
  | "\($s[0] | sub("^github.com/[^/]+/[^/]+/?"; "./")) \($s[1])\(if $why == "" then "" else ": " + $why end)"
' "$out" | sort)"
if [ -n "$skips" ]; then
  n="$(printf '%s\n' "$skips" | wc -l | tr -d ' ')"
  echo "$n tests skipped:"
  printf '%s\n' "$skips" | while IFS= read -r line; do
    echo "  $line"
    echo "::warning title=test skipped::$line"
  done
else
  echo "no test skipped"
fi
exit "$rc"
