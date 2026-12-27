#!/bin/sh
# part.sh unit|e2e <i>/<n>: run part i of n of the tests, so that n machines, or n
# runs side by side, share them. Every test is in exactly one part: they are dealt
# from what go itself lists, never from a list kept here.
# part.sh ssh <i>/<n> <test>...: the same of the tests named, which make
# test-ssh-linux passes. One that skips itself fails the part: they were asked for.
#
# The slow packages are dealt test by test, the others whole. SLOW only evens out
# how long the parts take: a package missing from it still runs.
set -eu

kind=${1:?usage: test/part.sh unit|e2e|ssh <i>/<n>}
part=${2:?usage: test/part.sh unit|e2e|ssh <i>/<n>}
i=${part%/*} n=${part#*/}
if ! [ "$i" -ge 1 ] || ! [ "$i" -le "$n" ]; then
	echo "part.sh: there is no part $part" >&2
	exit 2
fi
go=${GO:-go}
timeout=${TEST_TIMEOUT:-10m}

SLOW='./cmd ./internal/adapter/antigravity ./internal/adapter/codex ./internal/api ./internal/node/local ./internal/state ./internal/ui/tui'

# deal prints the lines of stdin that are this part's.
deal() { awk -v i="$i" -v n="$n" 'NR % n == i % n'; }

# tests prints the regexp of this part's tests of packages. A name that two
# packages have is one line, so it runs in both, in one part. It lists with -race,
# as the tests run: what it compiles is then what they need.
tests() {
	list=$("$go" test -race -list . "$@")
	printf '%s\n' "$list" | grep -E '^(Test|Example|Fuzz)' | sort -u | deal | paste -sd'|' -
}

status=0
run() {
	echo "== $1"
	shift
	"$@" || status=1
}

case $kind in
unit)
	# shellcheck disable=SC2086 # SLOW is a list
	names=$(tests $SLOW)
	# shellcheck disable=SC2086
	slow=$("$go" list $SLOW)
	all=$("$go" list ./...)
	others=$(printf '%s\n' "$all" | grep -vxF "$slow" | deal)
	# shellcheck disable=SC2086
	run "the slow packages, part $part" "$go" test -race -count=1 -timeout="$timeout" -run "^($names)\$" $SLOW
	# shellcheck disable=SC2086
	run "the other packages, part $part" "$go" test -race -count=1 -timeout="$timeout" $others
	if [ "$i" = "$n" ]; then
		run "the fake provider" "$go" test -race -count=1 -timeout="$timeout" -tags=attnfake ./internal/provider/...
		run "the fake provider, built in" "$go" test -race -count=1 -timeout="$timeout" -tags=attnfake -run='^TestProvidersBuiltIn$' ./internal/api
	fi
	;;
e2e)
	names=$(tests -tags=e2e ./test/e2e)
	run "end to end, part $part" "$go" test -race -count=1 -timeout="$timeout" -tags=e2e -run "^($names)\$" ./test/e2e
	if [ "$i" = "$n" ]; then
		run "the tests' own processes" "$go" test -count=1 -tags=e2e -run '^(TestProcessesAreTheTestsOwn|TestTheProgramUnderRosetta)$' ./internal/platform
	fi
	;;
ssh)
	shift 2
	names=$(printf '%s\n' "$@" | deal | paste -sd'|' -)
	log=$(mktemp)
	trap 'rm -f "$log"' EXIT
	echo "== over ssh, part $part: $names"
	{ "$go" test -race -count=1 -v -timeout="$timeout" -tags=e2e -run "^($names)\$" ./test/e2e || echo "part.sh: failed"; } 2>&1 | tee "$log"
	if grep -qE '^(part\.sh: failed|--- SKIP)' "$log"; then
		status=1
	fi
	;;
*)
	echo "part.sh: unit, e2e or ssh, not $kind" >&2
	exit 2
	;;
esac
exit $status
