#!/bin/sh
# Finds tests of cmd/outpost whose work outlives them: something still writes into the test's temporary folder after
# the test has ended. Such a test fails now and then with "TempDir RemoveAll cleanup: ... directory not empty", when the
# write lands in the moment the folder is removed, and passes hundreds of times before that.
#
#   sh testing/late_writes.sh                 every test (about 3 minutes on 4 processors)
#   sh testing/late_writes.sh TestA TestB     these tests, one after another
#
# It compiles the tests with Go's own testing package changed in one place (go build -overlay, nothing on the machine
# is touched): before a test's folder is removed it waits LATE_MS (400) and fails the test if a file in it was
# written meanwhile, naming the files. SPLIT_JOBS is as in split_test.sh; the default here is higher, since the tests
# mostly wait.
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"
src=$(go env GOROOT)/src/testing
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
trap 'exit 130' INT TERM

line='if err := removeAll(c.tempDir); err != nil {'
if [ "$(grep -cF "$line" "$src/testing.go")" != 1 ]; then
	echo "late_writes.sh: Go's testing package has changed; look for where it removes c.tempDir and change this script" >&2
	exit 1
fi
awk -v line="$line" 'index($0, line) { print "lateWrites(c, c.tempDir)" } { print }' "$src/testing.go" >"$dir/testing.go"
cat >"$dir/late.go" <<'GO'
package testing

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func lateFiles(dir string) map[string]string {
	m := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // gone meanwhile
		}
		if i, err := d.Info(); err == nil && !d.IsDir() {
			m[p] = fmt.Sprint(i.ModTime().UnixNano(), i.Size())
		} else if err == nil {
			m[p] = "folder"
		}
		return nil
	})
	return m
}

func lateWrites(c *common, dir string) {
	ms, err := strconv.Atoi(os.Getenv("LATE_MS"))
	if err != nil {
		ms = 400
	}
	was := lateFiles(dir)
	time.Sleep(time.Duration(ms) * time.Millisecond)
	var late []string
	for p, v := range lateFiles(dir) {
		if was[p] != v {
			late = append(late, strings.TrimPrefix(p, dir))
		}
	}
	if len(late) > 0 {
		sort.Strings(late)
		c.Errorf("written after the test had ended: %s\nwait for the work the test started before it ends (testing/README.md, \"Tests that fail at random\")", strings.Join(late, ", "))
	}
}
GO
printf '{"Replace":{"%s/testing.go":"%s/testing.go","%s/zz_late.go":"%s/late.go"}}\n' "$src" "$dir" "$src" "$dir" >"$dir/overlay.json"
export GOFLAGS="${GOFLAGS:-} -overlay=$dir/overlay.json"
if [ $# = 0 ]; then
	jobs=$(($(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4) * 3))
	SPLIT_JOBS=${SPLIT_JOBS:-$jobs} sh testing/split_test.sh ./cmd/outpost
else
	go test -count=1 -run "^($(IFS='|'; echo "$*"))\$" ./cmd/outpost
fi
