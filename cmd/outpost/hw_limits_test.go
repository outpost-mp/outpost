package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMemoryLimitOfAContainer(t *testing.T) {
	unixOnly(t) // control groups are a thing of Linux
	const gb = 1 << 30
	files := func(kv ...string) string {
		dir := t.TempDir()
		for i := 0; i < len(kv); i += 2 {
			p := filepath.Join(dir, kv[i])
			os.MkdirAll(filepath.Dir(p), 0o700)
			os.WriteFile(p, []byte(kv[i+1]), 0o600)
		}
		return dir
	}
	v2 := func(max string) string {
		return files("memory.max", max+"\n", "memory.current", "3221225472\n", "memory.swap.current", "1048576\n",
			"memory.stat", "anon 5\nactive_file 1073741824\ninactive_file 536870912\n")
	}
	v1 := func(max string) string {
		return files("memory/memory.limit_in_bytes", max+"\n", "memory/memory.usage_in_bytes", "3221225472\n",
			"memory/memory.stat", "active_file 1\ntotal_active_file 1073741824\ntotal_inactive_file 536870912\n")
	}
	host := func() map[string]uint64 {
		return map[string]uint64{"MemTotal": 64 * gb, "MemAvailable": 50 * gb, "SwapTotal": 8 * gb, "SwapFree": gb}
	}
	for _, c := range []struct {
		name         string
		root         string
		total, avail uint64
	}{
		{"version 2", v2("4294967296"), 4 * gb, 5 * gb / 2},
		{"version 1", v1("4294967296"), 4 * gb, 5 * gb / 2},
		{"no limit, version 2", v2("max"), 64 * gb, 50 * gb},
		{"no limit, version 1", v1("9223372036854771712"), 64 * gb, 50 * gb},
		{"more than the machine has", v2("999999999999"), 64 * gb, 50 * gb},
		{"used up", v2("1073741824"), gb, 0},
		{"no control groups", t.TempDir(), 64 * gb, 50 * gb},
	} {
		mi := host()
		capMeminfo(mi, c.root)
		if mi["MemTotal"] != c.total || mi["MemAvailable"] != c.avail {
			t.Errorf("%s: %d total, %d available, want %d and %d", c.name, mi["MemTotal"], mi["MemAvailable"], c.total, c.avail)
		}
	}
	mi := host()
	mi["MemAvailable"] = gb // the machine is fuller than the container
	capMeminfo(mi, v2("4294967296"))
	if mi["MemAvailable"] != gb || mi["SwapTotal"]-mi["SwapFree"] != 1<<20 {
		t.Errorf("a full machine: %v", mi)
	}
}

func TestCPULimitOfAContainer(t *testing.T) {
	for _, c := range []struct {
		files map[string]string
		want  int
	}{
		{map[string]string{"cpu.max": "50000 100000\n"}, 1},
		{map[string]string{"cpu.max": "100000 100000\n"}, 1},
		{map[string]string{"cpu.max": "150000 100000\n"}, 2},
		{map[string]string{"cpu.max": "max 100000\n"}, 0},
		{map[string]string{"cpu/cpu.cfs_quota_us": "400000\n", "cpu/cpu.cfs_period_us": "100000\n"}, 4},
		{map[string]string{"cpu/cpu.cfs_quota_us": "-1\n", "cpu/cpu.cfs_period_us": "100000\n"}, 0},
		{nil, 0},
	} {
		dir := t.TempDir()
		for name, text := range c.files {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700)
			os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)
		}
		if got := cgroupCPUs(dir); got != c.want {
			t.Errorf("%v: %d, want %d", c.files, got, c.want)
		}
	}
}
