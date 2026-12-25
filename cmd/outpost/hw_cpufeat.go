package main

import (
	"os"
	"runtime"
	"strings"
	"sync"
)

// cpuLacksAVX2 reports whether this is an x86-64 CPU that is known to lack AVX2 (for
// example Ivy Bridge Xeons in a 2013 Mac Pro). Unknown (including Windows) counts as "has
// it", so nothing changes for machines that cannot be checked.
func cpuLacksAVX2() bool {
	if runtime.GOARCH != "amd64" {
		return false
	}
	switch runtime.GOOS {
	case "linux":
		b, err := os.ReadFile("/proc/cpuinfo")
		if err != nil {
			return false
		}
		return flagsLackAVX2(string(b), "flags")
	case "darwin":
		out := cmdOut("sysctl", "-n", "machdep.cpu.leaf7_features")
		feat := cmdOut("sysctl", "-n", "machdep.cpu.features")
		if strings.TrimSpace(feat) == "" {
			return false // could not read the CPU flags
		}
		return !strings.Contains(" "+strings.ToUpper(out)+" ", " AVX2 ")
	}
	return false
}

// flagsLackAVX2 reads /proc/cpuinfo text: true when it has a flags line and avx2 is not on it.
func flagsLackAVX2(cpuinfo, key string) bool {
	for _, line := range strings.Split(cpuinfo, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		return !strings.Contains(" "+v+" ", " avx2 ")
	}
	return false
}

// vmThreadsMin: below this many CPUs, giving one up costs more than it protects.
const vmThreadsMin = 8

// vmThreads is the thread count to start llama-server with in a Linux virtual machine, or 0 to leave it
// to llama.cpp. llama.cpp uses one thread per physical core, which on a real machine leaves the second
// hardware threads for everything else. A virtual machine usually shows every virtual CPU as a core of
// its own, so llama.cpp takes them all, and its threads wait for each other at every step: one other busy
// program then stalls them all (measured: 13 down to 3 tok/s). One CPU left free avoids that.
// Also set where this program may not use the whole machine.
var vmThreads = sync.OnceValue(func() int {
	if runtime.GOOS != "linux" {
		return 0
	}
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return 0
	}
	if all := strings.Count("\n"+string(b), "\nprocessor"); cpuCount() < all {
		// Not all of the machine is ours (a container with a CPU limit), and llama.cpp counts the whole machine.
		c := CPUInfo{Cores: all}
		linuxCPU(&c)
		return min(cpuCount(), c.Cores)
	}
	return vmThreadsFrom(string(b), runtime.NumCPU())
})

// vmThreadsFrom reads /proc/cpuinfo text (x86). cpus is the number of CPUs this process may use.
func vmThreadsFrom(cpuinfo string, cpus int) int {
	if cpus < vmThreadsMin {
		return 0
	}
	vm := false
	siblings, cores := "", ""
	for _, line := range strings.Split(cpuinfo, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "flags":
			vm = vm || strings.Contains(" "+v+" ", " hypervisor ")
		case "siblings":
			siblings = v
		case "cpu cores":
			cores = v
		}
	}
	if !vm || siblings != cores { // siblings above cores: the virtual machine shows hyper-threads
		return 0
	}
	return cpus - 1
}
