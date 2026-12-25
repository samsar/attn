package hostinstall

// The scripts attn runs on a host, by /bin/sh, through sshconn's Exec.
// They hold no single quote or backslash, so a login shell passes them on
// whole, and take only tokens as arguments. They act on $HOME/.attn alone
// (umask 077), refuse a home that is a symlink, has no attn marker, or
// holds a daemon's attn.db, and delete nothing but that home, behind those
// checks. Each answers in key=value lines.

// probeScript says what the host is and what ~/.attn holds. Its arguments
// are pairs of a build's directory name and SHA-256: has=<name> says that
// build is there and hashes right. It counts the sessions of attn's tmux, and
// says run=<id> for each that is one of attn's runs. It asks with the tmux
// recorded as starting its server, else the first on PATH: a host's PATH here
// may find an older tmux than the one attn runs. A server that runs but won't
// list its sessions to that tmux (a client of another version) is unlisted=1,
// not a count.
const probeScript = `h=$HOME/.attn
echo "os=$(uname -s)"
echo "arch=$(uname -m)"
echo "uid=$(id -u)"
u=$(id -un)
echo "user=$u"
echo "home=$HOME"
echo "shell=${SHELL:-}"
if [ -L "$h" ]; then echo attn=symlink
elif [ ! -e "$h" ]; then echo attn=absent
elif [ -f "$h/.attn-home" ]; then echo attn=attn
else echo attn=foreign
fi
sum() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d " " -f 1
}
if [ -f "$h/.attn-home" ] && [ ! -L "$h" ]; then
	if [ -e "$h/attn.db" ]; then echo daemon=1; fi
	if [ -f "$h/node/install.json" ]; then echo "install=$(head -c 4096 "$h/node/install.json")"; fi
	if [ -f "$h/node/id" ]; then echo "node=$(head -c 64 "$h/node/id")"; fi
	if [ -f "$h/node/log/log.json" ]; then echo "log=$(head -c 4096 "$h/node/log/log.json")"; fi
	if [ -L "$h/bin/attn" ]; then echo "current=$(readlink "$h/bin/attn")"; fi
	echo "size=$(du -sk "$h" 2>/dev/null | cut -f 1)"
	if [ -S "$h/tmux/sock" ]; then
		t=$(head -n 1 "$h/tmux/binary" 2>/dev/null)
		case $t in
		/*) [ -x "$t" ] || t= ;;
		*) t= ;;
		esac
		if [ -z "$t" ]; then t=$(command -v tmux 2>/dev/null); fi
		if [ -n "$t" ]; then
			if l=$("$t" -S "$h/tmux/sock" list-sessions 2>&1); then
				echo "sessions=$(echo "$l" | grep -c .)"
				echo "$l" | cut -d : -f 1 | grep -E "^r-[0-9a-f]{12}$" | sed "s/^/run=/"
			else
				case $l in
				"no server running on "*) ;;
				*) echo unlisted=1 ;;
				esac
			fi
		fi
	fi
	while [ $# -ge 2 ]; do
		if [ -f "$h/builds/$1/attn" ] && [ "$(sum "$h/builds/$1/attn")" = "$2" ]; then echo "has=$1"; fi
		shift 2
	done
fi
echo "df=$(df -Pk "$HOME" | tail -n 1)"
if command -v sha256sum >/dev/null 2>&1; then echo sum=sha256sum
elif command -v shasum >/dev/null 2>&1; then echo sum=shasum
fi
if command -v gzip >/dev/null 2>&1; then echo gzip=1; fi
if [ -e "/var/lib/systemd/linger/$u" ]; then echo linger=1
elif command -v loginctl >/dev/null 2>&1 && [ "$(loginctl show-user "$u" -p Linger --value 2>/dev/null)" = yes ]; then echo linger=1
fi
r=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
if [ -S "$r/systemd/private" ]; then echo manager=1; fi
if command -v systemd-run >/dev/null 2>&1; then echo systemd_run=1; fi
if t=$(command -v tmux 2>/dev/null); then
	echo "tmux=$t"
	echo "tmux_version=$(tmux -V 2>/dev/null)"
fi`

// pushScript takes a build on stdin, gzipped (gz) or not (raw), into
// builds/$1/attn, checked against SHA-256 $2. It makes ~/.attn with its
// marker if there is none, and removes it again if the push fails. The
// build goes to a .push- folder of its own, is synced and hashed there,
// then renamed into place; one a racer placed first is kept, and the
// push's copy dropped. A push cut off leaves nothing: its trap removes its
// folder, and the next push any older than an hour.
const pushScript = `umask 077
h=$HOME/.attn
made=0
ok=0
t=
cleanup() {
	if [ -n "$t" ]; then rm -rf "$t"; fi
	if [ "$made" = 1 ] && [ "$ok" != 1 ]; then rm -rf "$h"; fi
}
trap cleanup EXIT
trap "exit 5" HUP INT TERM
sum() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d " " -f 1
}
if [ -L "$h" ]; then echo refused=symlink; exit 3; fi
if [ ! -e "$h" ]; then
	mkdir -m 700 "$h" || exit 4
	made=1
	echo made=1
	cat > "$h/.attn-home" <<EOF || exit 4
{"format":1}
EOF
fi
if [ ! -f "$h/.attn-home" ]; then echo refused=foreign; exit 3; fi
if [ -e "$h/attn.db" ]; then echo refused=daemon; exit 3; fi
mkdir -p "$h/builds" || exit 4
find "$h/builds" -maxdepth 1 -name ".push-*" -mmin +60 -exec rm -rf {} + 2>/dev/null
t=$(mktemp -d "$h/builds/.push-XXXXXXXXXX") || exit 4
if [ "$3" = gz ]; then gzip -dc > "$t/attn"; else cat > "$t/attn"; fi || exit 4
chmod 700 "$t/attn" || exit 4
sync "$t/attn" 2>/dev/null || sync
if [ "$(sum "$t/attn")" != "$2" ]; then echo refused=corrupt; exit 3; fi
d=$h/builds/$1
mkdir -p "$d" || exit 4
if [ -f "$d/attn" ] && [ "$(sum "$d/attn")" = "$2" ]; then
	echo placed=racer
else
	mv -f "$t/attn" "$d/attn" || exit 4
	sync "$d" 2>/dev/null
	echo placed=1
fi
ok=1`

// installScript runs attn node install from build $1, with the rest of
// its arguments, in ~/.attn.
const installScript = `ATTN_HOME=$HOME/.attn
export ATTN_HOME
b=$1
shift
exec "$ATTN_HOME/builds/$b/attn" node install "$@"`

// hooksScript runs attn node hooks with the arguments given in ~/.attn, by
// its current build.
const hooksScript = `ATTN_HOME=$HOME/.attn
export ATTN_HOME
exec "$ATTN_HOME/bin/attn" node hooks "$@"`

// HomeTmuxScopes matches the scopes ~/.attn's tmux servers run in where
// systemd keeps its node: attn-tmux- and 8 characters of each server's
// own. Another home's names hold 8 more of its path, so it matches none
// of theirs.
const HomeTmuxScopes = "attn-tmux-????????.scope"

// removeScript takes attn off the host, refusing while attn's tmux holds
// a session, or runs but won't list them (as the probe counts them):
// bin/attn first, so no new dial starts a node; then the node, by its
// unit and by node.pid, the latter only when it runs one of the home's
// builds; attn's tmux server, idle, and every scope its servers ran in,
// with whatever their agents left running there; lingering off where attn
// turned it on; then the home, only a directory with attn's marker and no
// attn.db. Last, any process still running one of its builds (one a dial
// started meanwhile) is killed, and it says what is left. A process runs a
// build when its executable is one, or its argv[0] where an emulator takes
// the executable's place.
const removeScript = `h=$HOME/.attn
XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
export XDG_RUNTIME_DIR
if [ -L "$h" ]; then echo refused=symlink; exit 3; fi
if [ ! -e "$h" ]; then echo gone=1; exit 0; fi
if [ ! -f "$h/.attn-home" ]; then echo refused=foreign; exit 3; fi
if [ -e "$h/attn.db" ]; then echo refused=daemon; exit 3; fi
r=$(cd "$h" && pwd -P) || exit 4
t=$(head -n 1 "$h/tmux/binary" 2>/dev/null)
case $t in
/*) [ -x "$t" ] || t= ;;
*) t= ;;
esac
if [ -z "$t" ]; then t=$(command -v tmux 2>/dev/null); fi
n=0
if [ -S "$h/tmux/sock" ] && [ -n "$t" ]; then
	if l=$("$t" -S "$h/tmux/sock" list-sessions 2>&1); then n=$(echo "$l" | grep -c .)
	else
		case $l in
		"no server running on "*) ;;
		*) echo refused=unlisted; exit 3 ;;
		esac
	fi
fi
if [ "$n" -gt 0 ]; then echo refused=sessions; exit 3; fi
ours() {
	case $(readlink "/proc/$1/exe" 2>/dev/null) in
	"$r"/builds/*) return 0 ;;
	esac
	case $(xargs -0 -n 1 < "/proc/$1/cmdline" 2>/dev/null | head -n 1) in
	"$r"/builds/* | "$h"/builds/*) return 0 ;;
	esac
	return 1
}
rm -f "$h/bin/attn"
if command -v systemctl >/dev/null 2>&1; then
	systemctl --user stop attn-node.service >/dev/null 2>&1
	systemctl --user reset-failed attn-node.service >/dev/null 2>&1
fi
p=$(head -c 32 "$h/node.pid" 2>/dev/null | tr -d " ")
case $p in
"" | *[!0-9]*) p= ;;
esac
if [ -n "$p" ] && ours "$p"; then
	kill -TERM "$p" 2>/dev/null
	i=0
	while kill -0 "$p" 2>/dev/null && [ $i -lt 150 ]; do
		sleep 0.1
		i=$((i + 1))
	done
	kill -KILL "$p" 2>/dev/null
	echo stopped=1
elif [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
	echo "node_left=$p"
fi
if [ -S "$h/tmux/sock" ] && [ -n "$t" ]; then "$t" -S "$h/tmux/sock" kill-server >/dev/null 2>&1; fi
if command -v systemctl >/dev/null 2>&1; then systemctl --user stop "` + HomeTmuxScopes + `" >/dev/null 2>&1; fi
if [ -f "$h/node/install.json" ] && grep -q "linger.:.attn" "$h/node/install.json"; then
	if loginctl disable-linger >/dev/null 2>&1; then echo linger=off; else echo linger=left; fi
fi
if [ -e "$h/attn.db" ]; then echo refused=daemon; exit 3; fi
rm -rf "$h"
for e in /proc/[0-9]*; do
	if ours "${e#/proc/}"; then kill -KILL "${e#/proc/}" 2>/dev/null && echo straggler=1; fi
done
if [ -e "$h" ]; then echo home_left=1; exit 4; fi
echo gone=1`
