#!/usr/bin/env bash
# What a session did against a Workspace daemon, from the daemon's own
# record. It reads the log on standard input, or the
# unit's journal when given a time to read from:
#
#   journalctl -u workspace -o cat --since "2026-11-13 09:00" | deploy/session-report.sh
#   deploy/session-report.sh "2026-11-13 09:00"
#
# It prints the calls by tool, the refusals by tool and code, the calls that
# took longest, the hosts a command reached outside the machine and the
# hosts it was refused. The record holds no argument and no result, so neither does this.
set -euo pipefail
if [ $# -gt 0 ]; then
  exec < <(journalctl -u workspace -o cat --since "$1")
fi
awk '
function field(name,    i, kv) {
  for (i = 1; i <= NF; i++) { split($i, kv, "="); if (kv[1] == name) return substr($i, length(name) + 2) }
  return ""
}
/msg=call/ {
  tool = field("tool"); ms = field("ms") + 0; code = field("refused")
  calls[tool]++; total++; time[tool] += ms
  if (code != "") { refusals[tool " " code]++; refused++ }
  if (ms > slowest_ms[tool]) slowest_ms[tool] = ms
  if (field("call") != "") with_id++
}
/msg=connection/ {
  host = field("host") ":" field("port")
  if (field("allowed") == "true") reached[host]++; else refused_hosts[host]++
}
/without the workspace.s token/ { unauthorised++ }
/msg=proof/ { if (field("refused") == "true") proof_refused++; else proof_other++ }
END {
  printf "calls: %d, of which %d were refused\n", total, refused
  print "\nby tool (calls, total ms, longest ms):"
  for (t in calls) printf "  %-16s %4d %8d %8d\n", t, calls[t], time[t], slowest_ms[t] | "sort"
  close("sort")
  print "\nrefusals (count, tool, code):"
  n = 0
  for (r in refusals) { printf "  %4d  %s\n", refusals[r], r | "sort -rn"; n++ }
  close("sort -rn")
  if (n == 0) print "  none"
  print "\nhosts a command reached outside the machine (connections, host:port):"
  n = 0
  for (h in reached) { printf "  %4d  %s\n", reached[h], h | "sort -rn"; n++ }
  close("sort -rn")
  if (n == 0) print "  none"
  print "\nhosts a command asked for and was refused (connections, host:port):"
  n = 0
  for (h in refused_hosts) { printf "  %4d  %s\n", refused_hosts[h], h | "sort -rn"; n++ }
  close("sort -rn")
  if (n == 0) print "  none"
  print ""
  printf "calls that carried an id of the caller: %d\n", with_id
  printf "requests refused for want of the token: %d\n", unauthorised
  if (proof_refused + proof_other > 0) printf "starts in this log: attempts refused %d, not refused or not made %d\n", proof_refused, proof_other
}'
