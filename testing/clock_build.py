# Builds an Outpost whose idea of the date can be moved while it runs, for testing/clock_drill.py. The machine's own clock
# is not touched: `go build -overlay` swaps in a copy of Go's time.now that adds an offset, read twice a second from
# the file named by OUTPOST_CLOCK_FILE (seconds, may be negative; no file = no offset). Go's monotonic clock is left
# alone, as it is when a real clock is set. Nothing of this is in the product. linux/amd64 only.
#
#   python3 testing/clock_build.py /tmp/outpost-clock
import json, os, subprocess, sys, tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

WRAP = """package runtime

import (
	"internal/runtime/atomic"
	_ "unsafe"
)

func realNow() (sec int64, nsec int32, mono int64)

var clockOffset atomic.Int64 // seconds

//go:linkname setClockOffset
func setClockOffset(sec int64) { clockOffset.Store(sec) }

//go:linkname time_now time.now
func time_now() (sec int64, nsec int32, mono int64) {
	sec, nsec, mono = realNow()
	return sec + clockOffset.Load(), nsec, mono
}
"""

SETTER = """package main

import (
	"os"
	"strconv"
	"strings"
	"time"
	_ "unsafe"
)

//go:linkname setClockOffset runtime.setClockOffset
func setClockOffset(sec int64)

var _ = startTestClock()

func startTestClock() bool {
	p := os.Getenv("OUTPOST_CLOCK_FILE")
	if p == "" {
		return false
	}
	read := func() {
		b, _ := os.ReadFile(p)
		n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		setClockOffset(n)
	}
	read()
	go func() {
		for range time.Tick(500 * time.Millisecond) {
			read()
		}
	}()
	return true
}
"""


def build(out, tags="e2e"):
    goroot = subprocess.check_output(["go", "env", "GOROOT"], cwd=ROOT, text=True).strip()
    asm = goroot + "/src/runtime/time_linux_amd64.s"
    text = open(asm).read()
    assert "TEXT time·now<ABIInternal>" in text, "this Go version keeps time.now elsewhere: adjust clock_build.py"
    with tempfile.TemporaryDirectory() as d:
        def put(name, body):
            open(d + "/" + name, "w").write(body)
            return d + "/" + name
        # package main's variables are set up in file name order, so the setter's file sorts first
        over = {asm: put("now.s", text.replace("TEXT time·now<ABIInternal>", "TEXT ·realNow<ABIInternal>")),
                goroot + "/src/runtime/timeasm.go": put("offset.go", WRAP),
                ROOT + "/cmd/outpost/aaa_clock_test_build.go": put("setter.go", SETTER)}
        subprocess.run(["go", "build", "-overlay", put("overlay.json", json.dumps({"Replace": over})), "-ldflags=-checklinkname=0",
                        "-tags", tags, "-o", os.path.abspath(out), "./cmd/outpost"], cwd=ROOT, check=True, env={**os.environ, "CGO_ENABLED": "0", "GOARCH": "amd64", "GOOS": "linux"})


if __name__ == "__main__":
    build(sys.argv[1])
