# Builds an Outpost in which time runs faster, for testing/year_drill.py: `go build -overlay` swaps in a copy of a few files
# of Go's runtime, so every date, timer, ticker and timeout of the process runs at the speed written in a small shared file
# (the "warp" file, mapped by all processes, so the controller and its nodes always agree on the time). The speed can be
# changed while they run. File times read from the disk are turned into the same fast time. Kernel work, child programs,
# the network and the processor are not faster: at 500 times, 20 milliseconds of real work look like 10 seconds.
# It also adds a report on SIGUSR2 (folder OUTPOST_CENSUS_DIR): the length of every map, list and channel that hangs on the
# controller or the node or a package variable, and profiles of the memory and goroutines in use.
# Nothing of this is in the product. linux/amd64 only.
#
#   python3 testing/year_build.py /tmp/outpost-fast
import json, mmap, os, re, struct, subprocess, sys, tempfile, time

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SIZE, SEGS = 1 << 17, 4096


class Warp:
    """The shared clock. Layout, all int64: change counter (odd while written), monotonic base, fast base, speed, wall
    minus fast, number of segments, then per segment: real wall, fast wall, speed."""

    def __init__(self, path):
        with open(path, "wb") as f:
            f.write(bytes(SIZE))
        self.f = open(path, "r+b"); self.m = mmap.mmap(self.f.fileno(), SIZE)
        now = time.monotonic_ns()
        self.k, self.n, self.base, self.fast, self.x, self.off = 0, 0, now, now, 1, time.time_ns() - now
        self.put()

    def put(self):
        self.k += 1; struct.pack_into("<q", self.m, 0, self.k)
        self.off = self.off if self.n else time.time_ns() - time.monotonic_ns()
        assert self.n < SEGS, "too many speed changes"
        struct.pack_into("<qqq", self.m, 48 + 24 * self.n, time.time_ns(), self.fast + self.off, self.x)
        self.n += 1
        struct.pack_into("<qqqqq", self.m, 8, self.base, self.fast, self.x, self.off, self.n)
        self.k += 1; struct.pack_into("<q", self.m, 0, self.k)

    def speed(self, x):
        if x != self.x:
            now = time.monotonic_ns()
            self.base, self.fast, self.x = now, self.fast + (now - self.base) * self.x, x
            self.put()

    def time(self):
        """The date inside, in unix seconds."""
        return (self.fast + (time.monotonic_ns() - self.base) * self.x + self.off) / 1e9


FAST = """package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

type warpPage struct {
	k                         int64
	base, fast, speed, off, n int64
	seg                       [4096][3]int64
}

var warp *warpPage

//go:linkname setWarp
func setWarp(p unsafe.Pointer) { warp = (*warpPage)(p) }

//go:nosplit
func warpTime() (mono, off int64) {
	r := nanotime1()
	w := warp
	if w == nil {
		return r, 0
	}
	for {
		k := atomic.Loadint64(&w.k)
		mono, off = w.fast+(r-w.base)*w.speed, w.off
		if k&1 == 0 && atomic.Loadint64(&w.k) == k {
			return
		}
	}
}

// warpDelay is how long to really wait; never long, because the speed may change meanwhile.
//
//go:nosplit
func warpDelay(ns int64) int64 {
	if w := warp; w != nil && ns > 0 {
		return max(min(ns/w.speed, 5e6), 5e4)
	}
	return ns
}

func realNow() (sec int64, nsec int32, mono int64)

//go:linkname time_now time.now
func time_now() (sec int64, nsec int32, mono int64) {
	if warp == nil {
		return realNow()
	}
	m, off := warpTime()
	return (m + off) / 1e9, int32((m + off) % 1e9), m
}

// warpWall turns the time of a file into the fast time.
//
//go:linkname warpWall
func warpWall(ns int64) int64 {
	w := warp
	if w == nil {
		return ns
	}
	if s, n, _ := realNow(); ns > s*1e9+int64(n) {
		return ns // set by the program itself
	}
	for i := w.n - 1; i >= 0; i-- {
		if s := &w.seg[i]; ns >= s[0] {
			return s[1] + (ns-s[0])*s[2]
		}
	}
	return ns
}
"""

SETTER = """package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"reflect"
	"runtime"
	"runtime/pprof"
	"syscall"
	"unsafe"
)

//go:linkname setWarp runtime.setWarp
func setWarp(p unsafe.Pointer)

var _ = startWarp()
var censusRoot any

func startWarp() bool {
	runtime.MemProfileRate = 1024
	p := os.Getenv("OUTPOST_WARP_FILE")
	if p == "" {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		panic(err)
	}
	b, err := syscall.Mmap(int(f.Fd()), 0, %d, syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		panic(err)
	}
	f.Close()
	setWarp(unsafe.Pointer(&b[0]))
	return true
}

func startCensus(root any) {
	censusRoot = root
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGUSR2)
	go func() {
		for i := 0; ; i++ {
			<-ch
			base := fmt.Sprintf("%%s/%%d-%%04d", os.Getenv("OUTPOST_CENSUS_DIR"), os.Getpid(), i)
			runtime.GC()
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			out := map[string]int{"~heap": int(m.HeapAlloc), "~objects": int(m.HeapObjects), "~goroutines": runtime.NumGoroutine(), "~stacks": int(m.StackInuse)}
			seen := map[uintptr]bool{}
			var walk func(path string, v reflect.Value, depth int)
			walk = func(path string, v reflect.Value, depth int) {
				switch v.Kind() {
				case reflect.Pointer, reflect.Interface:
					if v.IsNil() || depth > 7 {
						return
					}
					if v.Kind() == reflect.Pointer {
						if seen[v.Pointer()] {
							return
						}
						seen[v.Pointer()] = true
					}
					walk(path, v.Elem(), depth+1)
				case reflect.Struct:
					for i := 0; i < v.NumField(); i++ {
						walk(path+"."+v.Type().Field(i).Name, v.Field(i), depth+1)
					}
				case reflect.Map, reflect.Slice, reflect.Chan, reflect.String:
					if n := v.Len(); n > 0 {
						out[path] = n
					}
				}
			}
			walk("root", reflect.ValueOf(censusRoot), 0)
			for k, v := range censusVars {
				walk("var."+k, reflect.ValueOf(v), 0)
			}
			for _, name := range []string{"heap", "goroutine"} {
				if f, err := os.Create(base + "." + name); err == nil {
					_ = pprof.Lookup(name).WriteTo(f, 0)
					f.Close()
				}
			}
			b, _ := json.Marshal(out)
			_ = os.WriteFile(base+".tmp", b, 0o600)
			_ = os.Rename(base+".tmp", base+".json")
		}
	}()
}

var censusVars = map[string]any{
%s}
"""


def package_vars(tags):
    """Names of the package variables of cmd/outpost that are compiled for linux/amd64."""
    d = ROOT + "/cmd/outpost"
    files = json.loads(subprocess.check_output(["go", "list", "-tags", tags, "-json=GoFiles", "."], cwd=d, text=True))["GoFiles"]
    names = []
    for f in files:
        text = open(d + "/" + f).read()
        for block in re.findall(r"^var \((.*?)^\)", text, re.S | re.M):
            block = re.sub(r"`[^`]*`", '""', block, flags=re.S)
            for m in re.findall(r"^\t([a-z_]\w*(?:, \w+)*)[ \t]+[^\s]", block, re.M):
                names += m.split(", ")
        for m in re.findall(r"^var ([a-zA-Z_]\w*(?:, \w+)*)[ \t]", text, re.M):
            names += m.split(", ")
    return sorted({n for n in names if n != "_"})


def build(out, tags="e2e", race=False):
    goroot = subprocess.check_output(["go", "env", "GOROOT"], cwd=ROOT, text=True).strip()
    rt, ours = goroot + "/src/runtime/", ROOT + "/cmd/outpost/"
    over = {}
    with tempfile.TemporaryDirectory() as d:
        def put(name, body):
            open(d + "/" + name, "w").write(body)
            return d + "/" + name

        def swap(path, *pairs):
            text = open(path).read()
            for a, b in pairs:
                assert text.count(a) == 1, f"{path} changed: adjust year_build.py ({a!r} is there {text.count(a)} times)"
                text = text.replace(a, b)
            over[path] = put(re.sub(r"\W", "_", path) + os.path.splitext(path)[1], text)

        swap(rt + "time_linux_amd64.s", ("TEXT time·now<ABIInternal>", "TEXT ·realNow<ABIInternal>"))
        over[rt + "timeasm.go"] = put("fast.go", FAST)
        swap(rt + "time_nofake.go", ("\treturn nanotime1()\n", "\tt, _ := warpTime()\n\treturn t\n"))
        swap(rt + "os_linux.go", ("\tts.setNsec(ns)\n\tfutex(", "\tts.setNsec(warpDelay(ns))\n\tfutex("))
        swap(rt + "netpoll_epoll.go", ("\tvar waitms int32\n", "\tvar waitms int32\n\tdelay = warpDelay(delay)\n"))
        swap(goroot + "/src/os/stat_linux.go", ("\tfs.modTime = time.Unix(fs.sys.Mtim.Unix())", "\tfs.modTime = time.Unix(0, warpWall(fs.sys.Mtim.Nano()))"),
             ("\t\"time\"\n)", "\t\"time\"\n\t_ \"unsafe\"\n)\n\n//go:linkname warpWall runtime.warpWall\nfunc warpWall(ns int64) int64"))
        swap(ours + "controller.go", ("\tc.mcpTestBuild()\n", "\tc.mcpTestBuild()\n\tstartCensus(c)\n"))
        swap(ours + "node.go", ("\tn.loadPaused()\n\tn.startControl()\n", "\tstartCensus(n)\n\tn.loadPaused()\n\tn.startControl()\n"))
        # package main's variables are set up in file name order, so the setter's file sorts first
        over[ours + "aaa_fast_test_build.go"] = put("setter.go", SETTER % (SIZE, "".join(f"\t{json.dumps(n)}: &{n},\n" for n in package_vars(tags))))
        subprocess.run(["go", "build", *(["-race"] if race else []), "-overlay", put("overlay.json", json.dumps({"Replace": over})), "-ldflags=-checklinkname=0",
                        "-tags", tags, "-o", os.path.abspath(out), "./cmd/outpost"], cwd=ROOT, check=True,
                       env={**os.environ, "CGO_ENABLED": "1" if race else "0", "GOARCH": "amd64", "GOOS": "linux"})


if __name__ == "__main__":
    build(sys.argv[1])
