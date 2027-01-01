#!/usr/bin/env bash
# Runs the tests that drive a real terminal app on a desktop of their own: a
# headless Sway, a session bus and a home folder, none of them yours. Needs
# ghostty, sway, wtype (which presses the keys), dbus-run-session, tmux and jq.
# make test-desktop runs it.
set -euo pipefail
for tool in ghostty sway swaymsg wtype dbus-run-session tmux jq; do
	command -v "$tool" >/dev/null || { echo "test-desktop: no $tool here" >&2; exit 1; }
done
lab=$(mktemp -d "${TMPDIR:-/tmp}/attn-desktop.XXXXXX")
trap 'rm -rf "$lab"' EXIT
mkdir -m 700 "$lab/run" "$lab/home"
"${GO:-go}" test -c -tags=desktop -o "$lab/ghostty.test" ./internal/terminal/ghostty
"${GO:-go}" test -c -tags=e2e,desktop -o "$lab/e2e.test" ./test/e2e
repo=$PWD
printf 'output HEADLESS-1 resolution 1400x900\n' >"$lab/sway.conf"
cat >"$lab/session.sh" <<'S'
sway -c "$LAB/sway.conf" >"$LAB/sway.log" 2>&1 &
for _ in $(seq 100); do
	SWAYSOCK=$(find "$XDG_RUNTIME_DIR" -maxdepth 1 -name 'sway-ipc.*.sock' | head -1)
	WAYLAND_DISPLAY=$(find "$XDG_RUNTIME_DIR" -maxdepth 1 -name 'wayland-?' -printf '%f\n' | head -1)
	[ -n "$SWAYSOCK" ] && [ -n "$WAYLAND_DISPLAY" ] && break
	sleep .1
done
# Whole, since the e2e tests move XDG_RUNTIME_DIR.
export SWAYSOCK WAYLAND_DISPLAY="$XDG_RUNTIME_DIR/$WAYLAND_DISPLAY"
status=0
# The e2e tests build attn, from their own folder.
cd "$REPO/test/e2e" || exit 1
for suite in ghostty e2e; do
	"$LAB/$suite.test" -test.run '^TestDesktop' -test.count=1 -test.timeout=90s -test.v || status=1
done
swaymsg exit >/dev/null 2>&1
exit $status
S
# env -i: nothing of your session reaches it, your bus and display above all.
# LIBGL_ALWAYS_SOFTWARE=1 passes, for graphics whose driver crashes Ghostty.
env -i LAB="$lab" REPO="$repo" GOCACHE="$("${GO:-go}" env GOCACHE)" GOMODCACHE="$("${GO:-go}" env GOMODCACHE)" GOFLAGS=-buildvcs=false PATH="$PATH" HOME="$lab/home" XDG_RUNTIME_DIR="$lab/run" XDG_SESSION_TYPE=wayland \
	LANG=C.UTF-8 SHELL=/bin/sh GTK_A11Y=none WLR_BACKENDS=headless WLR_LIBINPUT_NO_DEVICES=1 ${LIBGL_ALWAYS_SOFTWARE:+LIBGL_ALWAYS_SOFTWARE="$LIBGL_ALWAYS_SOFTWARE"} \
	timeout -k 5 200 dbus-run-session -- bash "$lab/session.sh" 2>"$lab/bus.log" || { status=$?; tail -20 "$lab/bus.log" >&2; exit "$status"; }
