package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// loadProgress is a number that grows while the process reads from its disk, moves data or computes: by 1000 (loadStep)
// for 16 MB or for 2 seconds of computing. 0 when it cannot be read.
func loadProgress(pid int) uint64 {
	var moved, ticks uint64
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid)); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			k, v, _ := strings.Cut(line, ": ")
			if k == "rchar" || k == "wchar" || k == "read_bytes" { // read_bytes also has what a mapped file reads
				n, _ := strconv.ParseUint(v, 10, 64)
				moved += n
			}
		}
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		// Behind the name, which may hold spaces: utime and stime are fields 14 and 15 of the whole line.
		if f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:])); len(f) > 12 {
			u, _ := strconv.ParseUint(f[11], 10, 64)
			s, _ := strconv.ParseUint(f[12], 10, 64)
			ticks = u + s // hundredths of a second
		}
	}
	return moved/(16<<20/1000) + ticks*5
}
