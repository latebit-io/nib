#!/bin/sh
# Runs install.sh into scratch folders and checks each case.
set -eu

# The caller's repository and installer settings are left out.
unset $(git rev-parse --local-env-vars)
unset NIB_BIN_DIR NIB_SRC NIB_REPO NIB_REF NIB_NO_TOAD

root=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
trap 'exit 131' QUIT
trap 'exit 141' PIPE
fails=0

fail() {
	echo "install-check: $1" >&2
	fails=$((fails + 1))
}

# run installs $src, or a clone of $repo, into $1.
src=$root
repo=
ref=
mkdir "$work/tmp"
run() {
	code=0
	TMPDIR=$work/tmp NIB_SRC=$src NIB_REPO=$repo NIB_REF=$ref NIB_NO_TOAD=1 NIB_BIN_DIR=$1 \
		sh "$root/install.sh" >"$work/out" 2>&1 || code=$?
	[ -z "$(ls -A "$work/tmp")" ] || fail "$1: the installer left $(ls -A "$work/tmp" | tr '\n' ' ')in its temporary folder"
	rm -rf "$work/tmp" && mkdir "$work/tmp"
	return "$code"
}

# clean checks $1 holds nib and nothing else.
clean() {
	[ "$(ls -A "$1")" = nib ] || fail "$2: the folder holds $(ls -A "$1" | tr '\n' ' ')"
}

# A new folder, with a space in its name.
bin="$work/new bin"
run "$bin" || fail "new folder: exit $?"
[ -f "$bin/nib" ] && [ -x "$bin/nib" ] || fail "new folder: no runnable nib"
"$bin/nib" --help 2>&1 | grep -q -- -toad || fail "new folder: nib --help does not list --toad"
clean "$bin" "new folder"

# An old link to a file.
bin=$work/link
mkdir -p "$bin"
echo old >"$work/old"
ln -s "$work/old" "$bin/nib"
run "$bin" || fail "link to a file: exit $?"
[ ! -L "$bin/nib" ] && [ -x "$bin/nib" ] || fail "link to a file: not replaced"
[ "$(cat "$work/old")" = old ] || fail "link to a file: its target changed"

# An old link to a folder.
bin=$work/folder-link
mkdir -p "$bin" "$work/target"
ln -s "$work/target" "$bin/nib"
run "$bin" || fail "link to a folder: exit $?"
[ ! -L "$bin/nib" ] && [ -f "$bin/nib" ] || fail "link to a folder: not replaced"
[ -z "$(ls -A "$work/target")" ] || fail "link to a folder: files landed inside it"
clean "$bin" "link to a folder"

# A folder named nib is refused.
bin=$work/folder
mkdir -p "$bin/nib"
if run "$bin"; then
	fail "folder named nib: installed anyway"
fi
grep -q "is a directory" "$work/out" || fail "folder named nib: no message"
clean "$bin" "folder named nib"

# A build that fails leaves the old nib.
bin=$work/broken
mkdir -p "$bin" "$work/src/cmd/nib"
echo old >"$bin/nib"
printf 'module broken\n\ngo 1.27\n' >"$work/src/cmd/nib/go.mod"
echo 'package main; func main() { undefined() }' >"$work/src/cmd/nib/main.go"
src=$work/src
if run "$bin"; then
	fail "failed build: exit 0"
fi
[ "$(cat "$bin/nib")" = old ] || fail "failed build: the old nib changed"
clean "$bin" "failed build"

# A folder that is no checkout is refused by name.
src=$work/target
if run "$work/none"; then
	fail "not a checkout: exit 0"
fi
grep -q "is not a nib checkout" "$work/out" || fail "not a checkout: no message"

# A file where the folder should be is refused.
src=$root
echo file >"$work/a-file"
if run "$work/a-file"; then
	fail "target is a file: exit 0"
fi
grep -q "is not a folder" "$work/out" || fail "target is a file: no message"

# Without NIB_SRC the branch or tag is cloned and built.
origin=$work/origin
mkdir -p "$origin/cmd/nib"
printf 'module tiny\n\ngo 1.27\n' >"$origin/cmd/nib/go.mod"
echo 'package main; import "fmt"; func main() { fmt.Println("tiny nib") }' >"$origin/cmd/nib/main.go"
# scratch runs git on the scratch repository, without global settings.
scratch() {
	GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -C "$origin" \
		-c user.name=check -c user.email=check@example.invalid -c commit.gpgsign=false -c tag.gpgsign=false "$@"
}
commit() {
	scratch add .
	scratch commit -q -m "$1"
}
scratch init -q
scratch symbolic-ref HEAD refs/heads/main
commit tiny
scratch tag v1
echo 'package main; import "fmt"; func main() { fmt.Println("tiny nib, later") }' >"$origin/cmd/nib/main.go"
commit later
bin=$work/cloned
src=
repo=file://$origin
ref=v1
run "$bin" || fail "clone of the tag: exit $?"
[ "$("$bin/nib" 2>/dev/null)" = "tiny nib" ] || fail "clone of the tag: the tagged source was not built"
ref=main
run "$bin" || fail "clone of the branch: exit $?"
[ "$("$bin/nib" 2>/dev/null)" = "tiny nib, later" ] || fail "clone of the branch: its newest source was not built"
clean "$bin" "clone of the branch"
ref=no-such-ref
if run "$bin"; then
	fail "clone of a missing ref: exit 0"
fi
[ "$("$bin/nib" 2>/dev/null)" = "tiny nib, later" ] || fail "clone of a missing ref: the old nib changed"
src=$root
repo=
ref=

# A relative folder is taken from the current one.
cd "$work"
run "rel/bin/" || fail "relative folder: exit $?"
cd "$root"
[ -x "$work/rel/bin/nib" ] || fail "relative folder: no nib in it"
grep -q "Installed nib in $work/rel/bin\.$" "$work/out" || fail "relative folder: not reported as an absolute path"

# A relative TMPDIR still builds, and is cleaned up.
mkdir -p "$work/reltmp"
cd "$work"
TMPDIR=reltmp NIB_SRC=$root NIB_NO_TOAD=1 NIB_BIN_DIR=$work/relbuild sh "$root/install.sh" >"$work/out" 2>&1 ||
	fail "relative TMPDIR: exit $?"
cd "$root"
[ -x "$work/relbuild/nib" ] || fail "relative TMPDIR: no nib built"
[ -z "$(ls -A "$work/reltmp")" ] || fail "relative TMPDIR: the temporary folder was left"

# Without HOME or NIB_BIN_DIR there is nowhere to install.
if (unset HOME NIB_BIN_DIR && TMPDIR=$work/tmp NIB_SRC=$root NIB_NO_TOAD=1 sh "$root/install.sh" >"$work/out" 2>&1); then
	fail "HOME unset: exit 0"
fi
grep -q "set HOME or NIB_BIN_DIR" "$work/out" || fail "HOME unset: no message"

# A script cut short runs nothing.
bin=$work/cut
mkdir -p "$bin"
echo old >"$bin/nib"
lines=$(($(wc -l <"$root/install.sh") - 1))
head -n "$lines" "$root/install.sh" | NIB_SRC=$root NIB_NO_TOAD=1 NIB_BIN_DIR=$bin sh >"$work/out" 2>&1 ||
	fail "cut script: exit $?"
[ "$(cat "$bin/nib")" = old ] || fail "cut script: the old nib changed"
clean "$bin" "cut script"

[ "$fails" -eq 0 ] || exit 1
echo "install-check: ok"
