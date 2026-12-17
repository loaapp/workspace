#!/bin/sh
# Make one release tarball from one built binary.
#
#   package-release.sh <version> <os> <arch> <binary> <out-dir>
#
# The tarball is workspace_<version>_<os>_<arch>.tar.gz and holds one directory
# of the same name: the binary, LICENSE.md, a README.txt that points at the
# installation document, the installer, and what the system needs (for linux the
# systemd unit and an example configuration; for darwin the LaunchAgent template
# and an example configuration). Run from the repository's root.
set -eu

if [ "$#" -ne 5 ]; then
	echo "usage: package-release.sh <version> <os> <arch> <binary> <out-dir>" >&2
	exit 2
fi
version=$1 os=$2 arch=$3 binary=$4 out=$5

case "$os" in
linux | darwin) ;;
*)
	echo "package-release.sh: os must be linux or darwin, not $os" >&2
	exit 2
	;;
esac
test -f "$binary" || { echo "package-release.sh: no binary at $binary" >&2; exit 1; }

name="workspace_${version}_${os}_${arch}"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
dir="$stage/$name"
mkdir -p "$dir" "$out"

install -m 0755 "$binary" "$dir/workspace"
cp LICENSE.md "$dir/LICENSE.md"
install -m 0755 deploy/install.sh "$dir/install.sh"
case "$os" in
linux)
	cp deploy/workspace.service deploy/workspace.yaml "$dir/"
	;;
darwin)
	cp deploy/run.loa.workspace.plist deploy/workspace.macos.yaml "$dir/"
	;;
esac

case "$os" in
linux) signed="The binary is not signed: check the tarball against SHA256SUMS." ;;
darwin) signed="The binary is signed with a Developer ID and notarized." ;;
esac

cat >"$dir/README.txt" <<README
Loa Workspace $version ($os, $arch)

Licensed under the MIT License: see LICENSE.md.

To install it, run the installer on this tarball, with SHA256SUMS beside it:

    sh install.sh $name.tar.gz

The steps and what each does are in the repository's docs/install.md, in the
section "From a release". $signed
README

# Members in a fixed order, and no time in the gzip header.
(
	cd "$stage"
	find "$name" -print | LC_ALL=C sort >list.txt
	# --no-recursion before -T: after it, GNU tar has already recursed into
	# the top directory, and every file is in the tarball twice, the second
	# time as a hardlink to itself, which macOS's tar refuses to extract
	tar --no-recursion -cf - -T list.txt | gzip -n >"$name.tar.gz.tmp"
	# each member once, and none a link: what any tar extracts
	members="$(tar -tvzf "$name.tar.gz.tmp")"
	if printf '%s\n' "$members" | grep -q '^h'; then
		echo "package-release: $name.tar.gz holds a hardlink member" >&2
		exit 1
	fi
	if [ -n "$(tar -tzf "$name.tar.gz.tmp" | LC_ALL=C sort | uniq -d)" ]; then
		echo "package-release: $name.tar.gz holds a member twice" >&2
		exit 1
	fi
)
mv "$stage/$name.tar.gz.tmp" "$out/$name.tar.gz"
echo "$out/$name.tar.gz"
