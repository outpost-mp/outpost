package main

import (
	"strconv"
	"strings"
)

// How `ps` shows a menu bar helper: the program and the first line of tray_darwin.js, which it is given as an argument.
const macHelperCommand = "/usr/bin/osascript -l JavaScript -e // Outpost menu bar helper."

// leftoverHelpers reads `ps -o pid=,ppid=,stat=,command=` and picks what an earlier tray left behind, for a tray (self)
// that has not started its own helper yet. kill: helpers whose tray is gone, either because this very process replaced
// itself with a newer version (same process ID, so they are still its children) or because it ended (parent 1).
// reap: children of this process that have already exited and wait to be collected.
// A helper from before this check, left like that, kept a processor core busy, so an update has to end it (see tray_darwin.js).
func leftoverHelpers(ps string, self int) (kill, reap []int) {
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil || pid <= 1 || pid == self {
			continue
		}
		if ppid == self && strings.HasPrefix(f[2], "Z") {
			reap = append(reap, pid)
			continue
		}
		rest := line
		for _, field := range f[:3] {
			rest = strings.TrimLeft(rest, " \t")[len(field):]
		}
		if (ppid == self || ppid == 1) && strings.HasPrefix(strings.TrimLeft(rest, " \t"), macHelperCommand) {
			kill = append(kill, pid)
		}
	}
	return kill, reap
}
