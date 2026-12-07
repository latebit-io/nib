#!/bin/sh
# Installs nib and, with uv present, Toad.
set -eu

need() {
	command -v "$1" >/dev/null 2>&1 || {
		echo "install.sh: $1 is required ($2)" >&2
		exit 1
	}
}

fail() {
	echo "install.sh: $1" >&2
	exit 1
}

# main runs only once the whole script has arrived.
main() {
	REPO=${NIB_REPO:-https://github.com/latebit-io/nib}
	REF=${NIB_REF:-main}
	BIN_DIR=${NIB_BIN_DIR:-}
	if [ -z "$BIN_DIR" ]; then
		[ -n "${HOME:-}" ] || fail "set HOME or NIB_BIN_DIR"
		BIN_DIR=$HOME/.local/bin
	fi
	# A relative folder is made absolute; a trailing slash goes.
	case $BIN_DIR in
	/*) ;;
	*) BIN_DIR=$PWD/$BIN_DIR ;;
	esac
	BIN_DIR=${BIN_DIR%/}
	if [ -e "$BIN_DIR" ] && [ ! -d "$BIN_DIR" ]; then
		fail "$BIN_DIR is not a folder"
	fi
	if [ -d "$BIN_DIR/nib" ] && [ ! -L "$BIN_DIR/nib" ]; then
		fail "$BIN_DIR/nib is a directory; move it away first"
	fi

	need go https://go.dev/dl
	# A relative TMPDIR is made absolute.
	case ${TMPDIR:-/} in
	/*) ;;
	*) TMPDIR=$PWD/$TMPDIR ;;
	esac
	tmp=$(mktemp -d "${TMPDIR:-/tmp}/nib-install.XXXXXX")
	new=
	trap 'rm -rf "$tmp"; [ -z "$new" ] || rm -f "$new"' EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM
	trap 'exit 129' HUP
	trap 'exit 131' QUIT
	trap 'exit 141' PIPE

	# NIB_SRC builds an existing checkout in place of a clone.
	src=${NIB_SRC:-}
	if [ -z "$src" ]; then
		need git https://git-scm.com
		src=$tmp/nib
		echo "Fetching nib ($REF)..."
		git clone --quiet --depth 1 --branch "$REF" "$REPO" "$src"
	fi
	[ -d "$src/cmd/nib" ] || fail "$src is not a nib checkout: it has no cmd/nib"

	echo "Building nib..."
	mkdir -p "$tmp/out"
	(cd "$src/cmd/nib" && go build -trimpath -o "$tmp/out/nib" .)

	# The new binary replaces the old one by a rename.
	mkdir -p "$BIN_DIR"
	new=$(mktemp "$BIN_DIR/.nib.XXXXXX")
	cp "$tmp/out/nib" "$new"
	chmod 755 "$new"
	# A link to a folder is replaced, not followed.
	if [ -L "$BIN_DIR/nib" ] && [ -d "$BIN_DIR/nib" ]; then
		mv -fT "$new" "$BIN_DIR/nib" 2>/dev/null ||
			mv -fh "$new" "$BIN_DIR/nib" 2>/dev/null || {
			rm -f "$BIN_DIR/nib"
			mv -f "$new" "$BIN_DIR/nib"
		}
	else
		mv -f "$new" "$BIN_DIR/nib"
	fi
	new=
	echo "Installed nib in $BIN_DIR."

	if [ -z "${NIB_NO_TOAD+set}" ] && ! command -v toad >/dev/null 2>&1; then
		if command -v uv >/dev/null 2>&1; then
			echo "Installing Toad..."
			uv tool install batrachian-toad ||
				echo "install.sh: Toad was not installed; run: uv tool install batrachian-toad" >&2
		else
			echo "Toad is not installed. With uv (https://docs.astral.sh/uv): uv tool install batrachian-toad"
		fi
	fi

	case ":$PATH:" in
	*":$BIN_DIR:"* | *":$BIN_DIR/:"*) ;;
	*) echo "Add $BIN_DIR to your PATH." ;;
	esac
	echo "Next: nib login <profile> or LLM_API_KEY, then nib, or nib --toad."
}

main "$@"
