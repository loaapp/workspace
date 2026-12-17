#!/bin/sh
# Install a release of the Workspace daemon from its tarball.
#
#   sh install.sh <workspace_<version>_<os>_<arch>.tar.gz>
#
# It does not download: the repository is private, so a person signed in to
# GitHub does that (docs/install.md, "From a release"). Put SHA256SUMS beside the
# tarball; the tarball is checked against it before anything is read from it.
#
# On macOS it installs for the person who runs it, under their home, and
# touches nothing outside it: no sudo, and it does not start the daemon.
# On Linux it verifies and unpacks, then prints the steps of docs/install.md:
# a system user, a unit and directories in /etc and /var are root's work, they
# depend on where the workspace is, and they are not undone by running a script
# again, so a person does them knowing what each is.
set -eu

die() {
	echo "install.sh: $*" >&2
	exit 1
}

if [ "$#" -ne 1 ]; then
	echo "usage: sh install.sh <workspace_<version>_<os>_<arch>.tar.gz>" >&2
	exit 2
fi
tarball=$1
test -f "$tarball" || die "no file at $tarball"
base=$(basename "$tarball")
tdir=$(cd "$(dirname "$tarball")" && pwd)
sums="$tdir/SHA256SUMS"

case "$base" in
workspace_*_*_*.tar.gz) ;;
*) die "$base is not a release tarball (workspace_<version>_<os>_<arch>.tar.gz)" ;;
esac
stem=${base%.tar.gz}
arch=${stem##*_}
rest=${stem%_*}
os=${rest##*_}

# the tarball must be the one for this machine
case "$(uname -s)" in
Darwin) here_os=darwin ;;
Linux) here_os=linux ;;
*) die "this is neither macOS nor Linux" ;;
esac
case "$(uname -m)" in
arm64 | aarch64) here_arch=arm64 ;;
x86_64 | amd64) here_arch=amd64 ;;
*) die "unknown machine architecture $(uname -m)" ;;
esac
[ "$os" = "$here_os" ] && [ "$arch" = "$here_arch" ] ||
	die "$base is for $os/$arch and this machine is $here_os/$here_arch"

# verify, before anything is read from the tarball
test -f "$sums" || die "no SHA256SUMS beside the tarball ($sums); download it from the same release"
want=$(awk -v f="$base" '$2 == f || $2 == "*" f { print $1 }' "$sums")
[ -n "$want" ] || die "SHA256SUMS has no line for $base"
[ "$(printf '%s\n' "$want" | wc -l | tr -d ' ')" = 1 ] || die "SHA256SUMS has more than one line for $base"
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tarball" | awk '{ print $1 }')
else
	got=$(shasum -a 256 "$tarball" | awk '{ print $1 }')
fi
[ "$got" = "$want" ] || die "checksum mismatch for $base: SHA256SUMS says $want, the file is $got"
echo "checksum ok: $base"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tar -xzf "$tarball" -C "$work"
src="$work/$stem"
test -x "$src/workspace" || die "the tarball holds no $stem/workspace"

if [ "$os" = linux ]; then
	# unpacked beside the tarball, not in the temporary directory that is removed on exit
	dest="$tdir/$stem"
	rm -rf "$dest"
	cp -R "$src" "$dest"
	cat <<STEPS

Unpacked to $dest

On Linux this script does not do root's work. The steps, as root unless said
(docs/install.md has each in full):

  1. install -m 0755 -o root -g root $dest/workspace /usr/local/bin/workspace
  2. the user and the directories:      docs/install.md section 3
  3. the repository:                    section 4
  4. the configuration, from $dest/workspace.yaml, to /etc/workspace/workspace.yaml: section 5
  5. the token:  sudo -u workspace /usr/local/bin/workspace token new --config /etc/workspace/workspace.yaml
  6. the unit:   install -m 0644 $dest/workspace.service /etc/systemd/system/workspace.service
                 systemctl daemon-reload && systemctl enable --now workspace
  7. read the start's log:  journalctl -u workspace -n 50

An upgrade is step 1 and  systemctl restart workspace  (section 10a).
STEPS
	exit 0
fi

# ---- macOS ----

[ -n "${HOME:-}" ] && [ -d "$HOME" ] || die "HOME is not a directory"
# Escape what sed's replacement and its delimiter would take for syntax.
home_esc=$(printf '%s' "$HOME" | sed -e 's/[\\|&]/\\&/g')

bin_dir="$HOME/.local/bin"
support="$HOME/Library/Application Support/run.loa.workspace"
logs="$HOME/Library/Logs/Workspace"
agents="$HOME/Library/LaunchAgents"
config="$support/config/workspace.yaml"
plist="$agents/run.loa.workspace.plist"

mkdir -p "$bin_dir" "$support/data" "$support/config" "$logs" "$agents"
chmod 0700 "$support" "$support/data" "$support/config"

# An upgrade replaces the file by renaming a new one over it, not by writing
# into the one a running daemon has mapped.
install -m 0755 "$src/workspace" "$bin_dir/.workspace.new"
mv -f "$bin_dir/.workspace.new" "$bin_dir/workspace"
# A download by a browser carries a quarantine flag, which an unsigned binary
# cannot pass; gh and curl set none. The file was verified above, so it is cleared.
if xattr -p com.apple.quarantine "$bin_dir/workspace" >/dev/null 2>&1; then
	xattr -d com.apple.quarantine "$bin_dir/workspace"
	echo "cleared the quarantine flag on $bin_dir/workspace"
fi
echo "installed $bin_dir/workspace"

sed -e "s|__HOME__|$home_esc|g" "$src/run.loa.workspace.plist" >"$plist.new"
if command -v plutil >/dev/null 2>&1; then
	plutil -lint "$plist.new" >/dev/null || die "the LaunchAgent written from the template is not a valid plist"
fi
chmod 0644 "$plist.new"
mv -f "$plist.new" "$plist"
echo "installed $plist"

if [ -e "$config" ]; then
	echo "kept $config (it exists)"
	new_config=0
else
	sed -e "s|__HOME__|$home_esc|g" "$src/workspace.macos.yaml" >"$config.new"
	chmod 0600 "$config.new"
	mv "$config.new" "$config"
	echo "wrote an example configuration, $config"
	new_config=1
fi

version=$("$bin_dir/workspace" --version 2>&1) || die "the installed binary does not run: $version"
echo "$version"

case ":$PATH:" in
*":$bin_dir:"*) ;;
*) echo "note: $bin_dir is not on your PATH; the commands below use its full path" ;;
esac

if [ "$new_config" = 1 ]; then
	cat <<STEPS

Next:
  1. Edit "$config": set root to your repository's directory (and the rest, if you want it different).
STEPS
else
	echo
	echo "Next:"
fi
cat <<STEPS
  2. A token for the sessions that will call it (printed once; keep it):
       "$bin_dir/workspace" token new --config "$config"
  3. Only if the workspace is to fetch or push, its git credential (docs/decisions/git-credential.md first):
       "$bin_dir/workspace" secret set git --from-file - --config "$config"
  4. Start it, as you, in your login session:
       launchctl bootstrap gui/$(id -u) "$plist"
     and read its log:  tail -n 50 "$logs/workspace.err.log"
  An upgrade of a running daemon:  launchctl kickstart -k gui/$(id -u)/run.loa.workspace
  Take it away:                    launchctl bootout gui/$(id -u)/run.loa.workspace
STEPS
