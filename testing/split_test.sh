#!/bin/sh
# Runs one Go package's tests in several processes at once. cmd/outpost has over 2,000 tests that run one after another
# and share package variables, so t.Parallel is not an option; separate processes share nothing.
#
#   sh testing/split_test.sh [-race] ./cmd/outpost
#
#   SPLIT_JOBS=4      how many processes at once (default: see where jobs is set below)
#   SPLIT_SHARD=1/2   run only this part of the tests, for a job on each of several machines (default 1/1: all of them)
#   SPLIT_KEEP=dir    keep each process's full log there
#
# The names come from the compiled test binary itself, so a new test is always in exactly one group; every group also
# has to show that it started each of its tests, or the run fails. The groups wait in one queue, so a slow one does
# not hold up the others. It prints the full output of the tests that failed and the slowest tests of the run.
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

if [ "${1:-}" = --group ]; then # one process of the run below: --group <directory> <number>; works in the package folder
	dir=$2 n=$3 exe=$(go env GOEXE)
	cd "$(cat "$dir/pkgdir")"
	want=$(grep -c . "$dir/group.$n")
	rc=0
	"$dir/pkg.test$exe" -test.v -test.timeout 15m -test.run "^($(paste -sd'|' "$dir/group.$n"))\$" >"$dir/log.$n" 2>&1 </dev/null || rc=$?
	ran=$(grep '^=== RUN   [^/]*$' "$dir/log.$n" | sort -u | grep -c . || true)
	if [ "$rc" = 0 ] && [ "$ran" != "$want" ]; then
		echo "only $ran of the $want tests in this group started" >>"$dir/log.$n"
		rc=1
	fi
	if [ "$rc" = 0 ] && ! grep -qx PASS "$dir/log.$n"; then # a test that ends the whole process with status 0
		echo "the tests stopped before the end" >>"$dir/log.$n"
		rc=1
	fi
	[ "$rc" = 0 ] || echo "$n" >>"$dir/failed"
	exit 0 # xargs stops at some errors; the run below reads the list of failures instead
fi

race=""
if [ "${1:-}" = -race ]; then race=-race; shift; fi
pkg=${1:?usage: sh testing/split_test.sh [-race] ./package}
[ $# = 1 ] || { echo "usage: sh testing/split_test.sh [-race] ./package" >&2; exit 2; } # a -race at the end would be lost
jobs=${SPLIT_JOBS:-}
if [ -z "$jobs" ]; then
	cpus=$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)
	jobs=$cpus
	[ "$jobs" -le 8 ] || jobs=8
	# The tests mostly wait (timers, the network, the disk), so on Linux without -race several processes per processor
	# finish far sooner: three, at most 16, and no more than one for each GB of memory that is free. -race keeps one
	# per processor: it needs far more of both.
	if [ -z "$race" ] && [ "$(uname)" = Linux ]; then
		free=$(awk '/^MemAvailable:/ { print int($2 / 1048576) }' /proc/meminfo)
		more=$((cpus * 3))
		[ "$more" -le 16 ] || more=16
		[ "$more" -le "${free:-0}" ] || more=${free:-0}
		[ "$more" -le "$jobs" ] || jobs=$more
	fi
fi
shard=${SPLIT_SHARD:-1/1}
part=${shard%/*} parts=${shard#*/}
[ "$part" -ge 1 ] && [ "$part" -le "$parts" ] || { echo "SPLIT_SHARD=$shard: want 1/2, 2/2 and so on" >&2; exit 2; }

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
trap 'exit 130' INT TERM
start=$(date +%s)
if [ -n "$race" ]; then export CGO_ENABLED=1; fi
go list -f '{{.Dir}}' "$pkg" >"$dir/pkgdir"
check=""
case "$(cat "$dir/pkgdir"):${GOFLAGS:-}" in
*-overlay=*) ;; # late_writes.sh or leftovers.sh changed the testing package already, and Go takes one overlay
"$ROOT/cmd/outpost":*) # a test that leaves shared state changed fails (state_check.sh)
	mkdir "$dir/state"
	flags=$(sh "$ROOT/testing/state_check.sh" "$dir/state")
	check="$flags -vet=off" # go vet runs by itself in run_all.sh
	;;
esac
# shellcheck disable=SC2086 # race and check are flags or nothing
exe=$(go env GOEXE) # .exe on Windows, where a test could not start its own program again without it
go test $race $check -c -o "$dir/pkg.test$exe" "$pkg"
(cd "$(cat "$dir/pkgdir")" && "$dir/pkg.test$exe" -test.list . >"$dir/list")
# SPLIT_SKIP: a pattern of test names to leave out, for a machine that cannot run them (testing/node_check.sh)
grep -E '^(Test|Fuzz|Example)' "$dir/list" | { grep -vxE "${SPLIT_SKIP:-}" || true; } | awk -v p="$part" -v n="$parts" 'NR % n == p - 1' >"$dir/mine"
total=$(grep -c . "$dir/mine") || { echo "no tests found in $pkg" >&2; exit 1; }
groups=$((jobs * 8))
[ "$groups" -le "$total" ] || groups=$total
# dealt out like cards, so the slow tests of one file do not all land in one group
awk -v g="$groups" -v d="$dir" '{ f = d "/group." (NR % g); print >> f; close(f) }' "$dir/mine"
built=$(date +%s)
echo "$pkg: part $shard, $total tests in $groups groups, $jobs at a time (compiled in $((built - start)) s)"
i=0
while [ "$i" -lt "$groups" ]; do echo "$i"; i=$((i + 1)); done | xargs -P "$jobs" -n 1 sh "$ROOT/testing/split_test.sh" --group "$dir"

echo "slowest tests:"
cat "$dir"/log.* | sed -n 's/^--- [A-Z]*: \([^ ]*\) (\([0-9.]*\)s)$/\2 s  \1/p' | sort -rn | sed -n '1,15s/^/  /p'
if [ -n "${SPLIT_KEEP:-}" ]; then mkdir -p "$SPLIT_KEEP" && cp "$dir"/log.* "$SPLIT_KEEP/"; fi
done=$(ls "$dir"/log.* | grep -c .)
if [ "$done" != "$groups" ]; then echo "only $done of $groups groups ran" >&2; exit 1; fi
if [ -s "$dir/failed" ]; then
	while read -r n; do
		echo "---- failed group $n"
		# only the tests that failed: the part from one "=== RUN" of a whole test to the next, when it holds a failure
		awk 'function flush() { if (bad) printf "%s", buf; buf = ""; bad = 0 }
			/^=== RUN   [^\/]*$/ { flush() }
			/^ *--- FAIL|^panic:|^fatal error:|DATA RACE|^only [0-9]+ of the/ { bad = 1 }
			{ buf = buf $0 "\n" }
			END { bad = 1; flush() }' "$dir/log.$n"
	done <"$dir/failed"
	echo "FAIL	$pkg	$(($(date +%s) - start)) s" >&2
	exit 1
fi
echo "ok	$pkg	$(($(date +%s) - start)) s ($(cat "$dir"/log.* | grep -c '^--- SKIP' || true) skipped)"
