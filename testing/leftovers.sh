#!/bin/sh
# Finds work that a test of cmd/outpost leaves running and that reads a package variable which another test changes.
# The race detector reports such a pair only when the two tests happen to run one right after the other, so it fails
# once in many runs, and names the wrong test. Here every variable that some test assigns as a
# whole (name = value, not one element or field of it) is written after every test.
#
#   sh testing/leftovers.sh                 every test (about 5 minutes on 4 processors)
#   sh testing/leftovers.sh TestA TestB     these tests, one after another
#
# What it finds depends on timing, so it is a tool to run by hand and not a check of pull requests. In a report, "Write
# by leftoverWrite" is this script; the other half is the work that was left and the variable it reads. The remedy is a
# swappable (cmd/outpost/swappable.go), or waiting for the work before the test ends.
#
# Go's own testing package is changed in one place at build time (go build -overlay), nothing on the machine is touched.
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
src=$(go env GOROOT)/src/testing
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
trap 'exit 130' INT TERM

# In tRunner, before "defer func() {" and this line: so it runs after the test's clean-ups and before the next test.
line='		if len(t.sub) == 0 {'
if [ "$(grep -cxF "$line" "$src/testing.go")" != 1 ]; then
	echo "leftovers.sh: Go's testing package has changed; look for where tRunner runs a test's clean-ups and change this script" >&2
	exit 1
fi
awk -v line="$line" '$0 == line { print "defer func() { if t.level == 1 && AfterEach != nil { AfterEach() } }()" }
NR > 1 { print last } { last = $0 }
END { print last; print "var AfterEach func()" }' "$src/testing.go" >"$dir/testing.go"
go run ./testing/leftovers cmd/outpost >"$dir/touch_test.go"
printf '{"Replace":{"%s/testing.go":"%s/testing.go","%s/cmd/outpost/zz_touch_test.go":"%s/touch_test.go"}}\n' "$src" "$dir" "$ROOT" "$dir" >"$dir/overlay.json"
export GOFLAGS="${GOFLAGS:-} -overlay=$dir/overlay.json -vet=off" CGO_ENABLED=1
if [ $# = 0 ]; then
	sh testing/split_test.sh -race ./cmd/outpost
else
	go test -race -count=1 -run "^($(IFS='|'; echo "$*"))\$" ./cmd/outpost
fi
