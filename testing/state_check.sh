#!/bin/sh
# Prints the go build flags that add a check to the tests of cmd/outpost: a test that leaves shared state changed
# (a package variable a test assigns, local-only mode, the environment, the working folder, ...) fails and is named.
# Without it such a test passes, and a later one fails, only when the two happen to run in one process.
#
#   flags=$(sh testing/state_check.sh DIR) && GOFLAGS="$flags" go test ./cmd/outpost    DIR: an empty scratch folder
#
# split_test.sh does this for every run of ./cmd/outpost. Go's own testing package is changed in one place at build
# time (go build -overlay), nothing on the machine is touched.
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
src=$(go env GOROOT)/src/testing
dir=${1:?usage: sh testing/state_check.sh scratch-folder}

# In tRunner, before "defer func() {" and this line: so it runs after the test's clean-ups and before its result.
line='		if len(t.sub) == 0 {'
if [ "$(grep -cxF "$line" "$src/testing.go")" != 1 ]; then
	echo "state_check.sh: Go's testing package has changed; look for where tRunner runs a test's clean-ups and change this script" >&2
	exit 1
fi
awk -v line="$line" '$0 == line { print "if t.level == 1 && StateCheck != nil { after := StateCheck(); defer func() { if s := after(); s != \"\" && len(t.sub) == 0 { t.Errorf(\"%s\", s) } }() }" }
NR > 1 { print last } { last = $0 }
END { print last; print "var StateCheck func() func() string" }' "$src/testing.go" >"$dir/testing.go"
go run ./testing/leftovers -state cmd/outpost >"$dir/state_test.go"
printf '{"Replace":{"%s/testing.go":"%s/testing.go","%s/cmd/outpost/zz_state_test.go":"%s/state_test.go"}}\n' "$src" "$dir" "$ROOT" "$dir" >"$dir/overlay.json"
echo "-overlay=$dir/overlay.json"
