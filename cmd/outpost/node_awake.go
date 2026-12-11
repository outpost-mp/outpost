package main

import (
	"strconv"
	"strings"
)

// caffeinateFor reports whether a `ps -axo ppid=,command=` listing already
// holds a caffeinate started by this node (parent pid) for this node (-w pid).
// A node update or rollback re-executes the binary in place with the same pid,
// so the caffeinate the old image started keeps running; without this check
// each update added one more.
func caffeinateFor(psOut string, pid int) bool {
	p := strconv.Itoa(pid)
	for _, line := range strings.Split(psOut, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != p {
			continue
		}
		if !strings.HasSuffix(f[1], "caffeinate") {
			continue
		}
		args := f[2:]
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-w" && args[i+1] == p {
				return true
			}
		}
	}
	return false
}
