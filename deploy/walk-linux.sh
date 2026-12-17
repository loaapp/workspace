#!/bin/sh
# Walk docs/getting-started.md on a fresh Linux machine, from a release.
#
#   sh deploy/walk-linux.sh <tag>          e.g. v0.10.3
#
# For a machine that lives for one run (a CI runner made for the job): it installs the
# system unit for real, as getting-started.md §2 and install.md §1 to §9 say,
# and proves the start, the token and the checker. It prints each step's
# heading before it runs it and stops, non-zero, at the first that does not
# behave as the pages say. No git credential: the push is walked on a Mac.
#
# Needs: a user with passwordless sudo, systemd as init, `gh` on PATH, and
# GH_TOKEN set to a token that may read loaapp/workspace's releases (a job's
# own token with contents: read). The bearer token it makes is never printed.
set -eu

[ "$#" -eq 1 ] || { echo "usage: sh deploy/walk-linux.sh <tag>" >&2; exit 2; }
VERSION=$1
REPO=loaapp/workspace

step() { printf '\n==> %s\n' "$*"; }
fail() { echo "WALK FAILED: $*" >&2; exit 1; }
expect() { # expect <what> <text> <pattern>: the text holds the pattern
	printf '%s\n' "$2" | grep -q -- "$3" || fail "$1: expected '$3'"
}

step "1. What the machine needs (getting-started §1, install.md §1)"
case "$(uname -m)" in
aarch64 | arm64) SYSTEM=linux_arm64 ;;
x86_64 | amd64) SYSTEM=linux_amd64 ;;
*) fail "unknown architecture $(uname -m)" ;;
esac
sudo -n true || fail "sudo needs a password"
[ "$(ps -p 1 -o comm=)" = systemd ] || fail "systemd is not the first process"
command -v gh >/dev/null || fail "gh is not on PATH"
[ -n "${GH_TOKEN:-}" ] || fail "GH_TOKEN is not set"
if ! command -v git >/dev/null || ! command -v bwrap >/dev/null || ! command -v curl >/dev/null; then
	sudo DEBIAN_FRONTEND=noninteractive apt-get update -q
	sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q git bubblewrap curl
fi
echo "system $SYSTEM; $(git --version); bubblewrap $(bwrap --version); $(bash --version | head -1)"

step "2. Install from a release (getting-started §2)"
gh release list --repo "$REPO" --limit 5
mkdir -p "$HOME/Downloads/workspace-release"
cd "$HOME/Downloads/workspace-release"
gh release download "$VERSION" --repo "$REPO" --clobber \
	--pattern "workspace_*_${SYSTEM}.tar.gz" --pattern SHA256SUMS
ls -l
tar -xzf "workspace_${VERSION}_${SYSTEM}.tar.gz" "workspace_${VERSION}_${SYSTEM}/install.sh"
out=$(sh "workspace_${VERSION}_${SYSTEM}/install.sh" "workspace_${VERSION}_${SYSTEM}.tar.gz")
printf '%s\n' "$out"
expect "install.sh" "$out" "checksum ok: workspace_${VERSION}_${SYSTEM}.tar.gz"
expect "install.sh" "$out" "Unpacked to"
dest="$HOME/Downloads/workspace-release/workspace_${VERSION}_${SYSTEM}"

step "2b. install.sh refuses a tarball that does not match SHA256SUMS"
mkdir -p bad && cp SHA256SUMS bad/ && cp "workspace_${VERSION}_${SYSTEM}.tar.gz" bad/
printf 'x' >>"bad/workspace_${VERSION}_${SYSTEM}.tar.gz"
if out=$(sh "$dest/install.sh" "bad/workspace_${VERSION}_${SYSTEM}.tar.gz" 2>&1); then
	fail "install.sh accepted a changed tarball"
fi
printf '%s\n' "$out"
expect "install.sh on a changed tarball" "$out" "checksum mismatch"

step "3. The binary (install.sh's step 1)"
sudo install -m 0755 -o root -g root "$dest/workspace" /usr/local/bin/workspace
out=$(/usr/local/bin/workspace --version)
echo "$out"
expect "workspace --version" "$out" "$VERSION"

step "4. The user and the directories (install.md §3)"
sudo useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin workspace
sudo install -d -m 0750 -o root -g workspace /etc/workspace
sudo install -d -m 0755 -o root -g root /srv/workspace
sudo install -d -m 0750 -o workspace -g workspace /srv/workspace/app
sudo install -d -m 0700 -o workspace -g workspace /var/lib/workspace

step "5. The repository (install.md §4: a scratch repository, made on the machine)"
sudo -u workspace sh -c 'cd /srv/workspace/app && git init -q -b main &&
	printf "# walk\n" > README.md && git add README.md &&
	git -c user.name=walk -c user.email=walk@example.invalid commit -q -m "the walk'"'"'s first commit" &&
	git log --oneline'

step "6. The configuration (install.md §5, from the release's workspace.yaml)"
sudo install -m 0640 -o root -g workspace "$dest/workspace.yaml" /etc/workspace/workspace.yaml
sudo grep -v '^[[:space:]]*#' /etc/workspace/workspace.yaml | grep -v '^$'

step "7. The token (install.md §6; kept in a file, never printed)"
tok="$HOME/.config/loa/workspace.token"
mkdir -p "$HOME/.config/loa" && chmod 700 "$HOME/.config/loa"
(umask 077 && sudo -u workspace /usr/local/bin/workspace token new --config /etc/workspace/workspace.yaml >"$tok")
[ -s "$tok" ] || fail "workspace token new wrote nothing"
sudo test -s /var/lib/workspace/token.sha256 || fail "no token.sha256 in /var/lib/workspace"
echo "token in $tok ($(stat -c %a "$tok")), its hash in /var/lib/workspace/token.sha256"

step "8. The unit (install.md §7)"
sudo install -m 0644 "$dest/workspace.service" /etc/systemd/system/workspace.service
sudo systemctl daemon-reload
sudo systemctl enable --now workspace
i=0
until sudo journalctl -u workspace --no-pager -o cat | grep -q 'serving'; do
	i=$((i + 1))
	if [ "$i" -gt 60 ] || ! sudo systemctl is-active -q workspace; then
		sudo journalctl -u workspace --no-pager -n 80
		fail "the daemon did not reach 'serving'"
	fi
	sleep 1
done
log=$(sudo journalctl -u workspace --no-pager -o cat)
printf '%s\n' "$log" | tail -n 50
expect "the start's log" "$log" "refused=true"
expect "the start's log" "$log" "the confinement holds"
expect "the start's log" "$log" "serving"
if printf '%s\n' "$log" | grep -q 'refused=false'; then fail "an attempt of the start's proof was not refused"; fi

step "9. Without the token the daemon answers 401 (install.md §9.3)"
code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:7443/)
echo "$code"
[ "$code" = 401 ] || fail "without the token: $code, not 401"

step "10. The checker (install.md §9.2)"
/usr/local/bin/workspace conformance --endpoint http://127.0.0.1:7443/ --token-file "$tok" --commit ||
	fail "the checker failed a check (exit $?)"

step "11. The record of calls is in the log, with no token in it (getting-started §10)"
log=$(sudo journalctl -u workspace --no-pager -o cat)
printf '%s\n' "$log" | tail -n 15
if printf '%s\n' "$log" | grep -qF "$(cat "$tok")"; then fail "the token is in the daemon's log"; fi

step "12. Stop"
sudo systemctl disable --now workspace
rm -f "$tok"
echo
echo "WALK PASSED: $VERSION on $SYSTEM, getting-started.md §1, §2, §6 and §10 and install.md §1 to §9"
