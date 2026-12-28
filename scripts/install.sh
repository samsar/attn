#!/bin/sh
# Install attn: https://samsar.dev/attn
#
#   curl -fsSL https://github.com/samsar/attn/releases/latest/download/install.sh | sh
#
# It downloads the newest release from GitHub, checks it against the release's
# checksums, keeps it in ~/.local/share/attn/versions/<version>, and links
# ~/.local/bin/attn to it. It needs no sudo, edits no shell file and starts
# nothing: attn setup does the rest, and asks first.
#
# --dry-run says what it would do and changes nothing. Pass it, with a pipe, as
#   curl -fsSL https://github.com/samsar/attn/releases/latest/download/install.sh | sh -s -- --dry-run
# ATTN_VERSION=v0.5.0 installs that version instead of the newest.
set -eu

# main runs from the last line, so a download cut short runs nothing.
main() {
	repo=${ATTN_RELEASES:-https://github.com/samsar/attn/releases}
	dry=
	for arg; do
		case $arg in
		--dry-run) dry=yes ;;
		-h | --help) usage; exit 0 ;;
		*) fail "no option $arg: --dry-run is the only one" ;;
		esac
	done
	[ -n "${HOME:-}" ] || fail "HOME isn't set"
	share=$HOME/.local/share/attn/versions
	bin=$HOME/.local/bin/attn

	[ "$(id -u)" != 0 ] || [ -n "${ATTN_AS_ROOT:-}" ] ||
		fail "run it as yourself, not as root: attn is installed for one user (ATTN_AS_ROOT=1 if root is who you are here)"
	if [ -e "$HOME/.attn/node/install.json" ]; then
		fail "this machine is a host of an attn elsewhere, which put itself in ~/.attn and keeps itself up to date: there is nothing to install here"
	fi
	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) fail "attn runs on macOS and Linux, not on $(uname -s)" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "attn has no build for $(uname -m)" ;;
	esac
	# A shell under Rosetta says x86_64 on an Apple silicon Mac.
	if [ $os = darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
		arch=arm64
	fi
	other=$(command -v attn 2>/dev/null || true)
	case $other in
	'' | "$bin") ;;
	*) managed "$other" ;;
	esac
	if [ -e "$bin" ] || [ -L "$bin" ]; then
		case $(readlink "$bin" 2>/dev/null || true) in
		*/share/attn/versions/*) ;;
		*) fail "$bin is there already, and isn't this script's: move it away first" ;;
		esac
	fi

	version=${ATTN_VERSION:-$(newest)}
	case $version in
	v[0-9]*) ;;
	*) fail "couldn't learn the newest version from $repo" ;;
	esac
	case $version in
	*[!0-9A-Za-z.+-]*) fail "$version isn't a version of attn" ;;
	esac
	archive=attn_${os}_$arch.tar.gz
	url=$repo/download/$version
	into=$share/${version#v}

	if [ -n "$dry" ]; then
		say "attn $version for $os/$arch. This would:"
		[ -x "$into/attn" ] || say "  download  $url/$archive, and check it against $url/checksums.txt"
		[ -x "$into/attn" ] || say "  write     $into"
		say "  link      $bin to it"
		say "Nothing has changed."
		advise
		exit 0
	fi

	if [ ! -x "$into/attn" ]; then
		mkdir -p "$share"
		tmp=$(mktemp -d "$share/.new.XXXXXX")
		trap 'rm -rf "$tmp"' EXIT
		trap 'exit 1' HUP INT TERM
		say "Downloading attn $version for $os/$arch"
		get "$url/$archive" >"$tmp/$archive" || fail "couldn't download $url/$archive"
		get "$url/checksums.txt" >"$tmp/checksums.txt" || fail "couldn't download $url/checksums.txt"
		want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
		have=$(sha256 "$tmp/$archive")
		if [ -z "$want" ] || [ "$want" != "$have" ]; then
			fail "$archive isn't what the release says it is (sha256 $have, not ${want:-listed}): nothing was installed"
		fi
		mkdir "$tmp/attn"
		tar -xzf "$tmp/$archive" -C "$tmp/attn"
		"$tmp/attn/attn" --version >/dev/null || fail "attn $version doesn't run here"
		rm -rf "$into"
		mv "$tmp/attn" "$into"
	fi
	mkdir -p "$(dirname "$bin")"
	linked=$(readlink "$bin" 2>/dev/null || true)
	# A new link renamed over the old one: attn is there at every moment.
	ln -s "$into/attn" "$bin.new.$$"
	mv -f "$bin.new.$$" "$bin"
	"$bin" --version >/dev/null || fail "$bin doesn't run: is something of yours in its way?"
	say "Installed attn $version: $bin"
	advise
	prune "${linked##*/versions/}"
	[ -z "${ATTN_UPGRADING:-}" ] || return 0
	say ""
	say "Next: attn setup connects it to your coding agents, and attn opens the board."
}

# prune takes out the versions but the one installed now and the one before it,
# $1, which a daemon or a board may still run.
prune() {
	for old in "$share"/[0-9]*; do
		case $old in
		"$into" | "$share/${1%/attn}") ;;
		*) [ ! -d "$old" ] || rm -rf "$old" ;;
		esac
	done
}

usage() {
	say "Installs attn in ~/.local, with no sudo. --dry-run says what it would do."
}

# managed stops where another attn comes first on PATH, saying how that one is
# upgraded.
managed() {
	case $(resolve "$1") in
	*/Cellar/attn/*) fail "Homebrew installed attn here, at $1: brew upgrade attn" ;;
	/usr/bin/* | /usr/lib/attn/*) fail "your package manager installed attn here, at $1: upgrade it with that" ;;
	*/share/attn/versions/*) ;;
	*) fail "another attn is on your PATH, at $1: remove it first" ;;
	esac
}

resolve() {
	readlink -f "$1" 2>/dev/null || printf '%s\n' "$1"
}

# advise says what isn't in place yet.
advise() {
	case ":$PATH:" in
	*":$(dirname "$bin"):"*) ;;
	*)
		say ""
		# shellcheck disable=SC2088 # it is said, not run
		say "~/.local/bin isn't on your PATH. Add this line to your shell's startup file:"
		# shellcheck disable=SC2016 # so is this
		say '  export PATH="$HOME/.local/bin:$PATH"'
		;;
	esac
	if [ "$os" = darwin ] && ! command -v tmux >/dev/null 2>&1; then
		say ""
		say "attn runs the agents you start with it in tmux 3.5 or later, which isn't installed here."
	fi
}

# newest is the newest release's tag, from where its address leads.
newest() {
	if command -v curl >/dev/null 2>&1; then
		at=$(curl -fsSL --retry 2 -o /dev/null -w '%{url_effective}' "$repo/latest") || return 0
	else
		at=$(wget -q --max-redirect=0 -S -O /dev/null "$repo/latest" 2>&1 | awk 'tolower($1) == "location:" { print $2 }' | tail -1)
	fi
	printf '%s\n' "${at##*/}"
}

get() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 2 "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -qO- "$1"
	else
		fail "it needs curl or wget"
	fi
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
}

say() { printf '%s\n' "$*"; }

fail() {
	printf 'attn: %s\n' "$*" >&2
	exit 1
}

main "$@"
