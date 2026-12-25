package main

// What a container (or any other control group with a limit) leaves of the machine. /proc/meminfo and /proc/cpuinfo
// show the whole machine there, so a node with a 4 GB limit on a 64 GB machine was given models that the kernel then
// ended it for.

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

var cgroupRoot = "/sys/fs/cgroup" // a variable for tests

type memLimit struct {
	limit, used, swap uint64
}

// cgroupMemory reads the memory limit this program runs under. ok is false when there is none. In a container the
// top of the control group tree is the container's own group; outside one that folder has no limit file (version 2) or
// one that says "no limit" (version 1).
func cgroupMemory(root string) (m memLimit, ok bool) {
	read := func(name string) (uint64, bool) {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return 0, false
		}
		v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64) // "max" is no number
		return v, err == nil
	}
	stat, cur := "memory.stat", uint64(0)
	if m.limit, ok = read("memory.max"); ok {
		cur, _ = read("memory.current")
		m.swap, _ = read("memory.swap.current")
	} else if m.limit, ok = read("memory/memory.limit_in_bytes"); ok {
		stat = "memory/memory.stat"
		cur, _ = read("memory/memory.usage_in_bytes")
	}
	if !ok || m.limit == 0 {
		return memLimit{}, false
	}
	// Files kept in memory count as used here, but the kernel gives them back when a program needs the room.
	files := cgroupFileCache(filepath.Join(root, stat))
	m.used = cur - min(files, cur)
	return m, true
}

func cgroupFileCache(path string) (n uint64) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0 // then all of it counts as used, which is the careful side
	}
	total := strings.HasSuffix(path, "memory/memory.stat") // version 1 counts groups below this one under total_ names only
	for _, line := range strings.Split(string(b), "\n") {
		k, v, _ := strings.Cut(line, " ")
		if total {
			var is bool
			if k, is = strings.CutPrefix(k, "total_"); !is {
				continue
			}
		}
		if k == "active_file" || k == "inactive_file" {
			x, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			n += x
		}
	}
	return n
}

// capMeminfo turns the machine's /proc/meminfo into what this program may use.
func capMeminfo(mi map[string]uint64, root string) {
	m, ok := cgroupMemory(root)
	if !ok || mi["MemTotal"] == 0 || m.limit >= mi["MemTotal"] {
		return
	}
	mi["MemTotal"] = m.limit
	mi["MemAvailable"] = min(mi["MemAvailable"], m.limit-min(m.used, m.limit))
	mi["SwapTotal"], mi["SwapFree"] = m.swap, 0
}

// cgroupCPUs is the CPU limit rounded up to whole CPUs, or 0 when there is none.
func cgroupCPUs(root string) int {
	read := func(name string) (string, bool) {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(string(b)), true
	}
	quota, period := "", ""
	if v, ok := read("cpu.max"); ok {
		quota, period, _ = strings.Cut(v, " ")
	} else if v, ok := read("cpu/cpu.cfs_quota_us"); ok {
		quota = v
		period, _ = read("cpu/cpu.cfs_period_us")
	}
	q, err1 := strconv.Atoi(quota) // "max" and -1: no limit
	p, err2 := strconv.Atoi(period)
	if err1 != nil || err2 != nil || q <= 0 || p <= 0 {
		return 0
	}
	return (q-1)/p + 1
}

// cpuCount is how many CPUs this program may use: those it may run on, less where a container has a CPU limit. Go
// reads that limit for GOMAXPROCS, but never goes below 2.
func cpuCount() int {
	if runtime.GOOS != "linux" {
		return runtime.NumCPU()
	}
	n := min(runtime.NumCPU(), runtime.GOMAXPROCS(0))
	if l := cgroupCPUs(cgroupRoot); l > 0 {
		n = min(n, l)
	}
	return n
}
