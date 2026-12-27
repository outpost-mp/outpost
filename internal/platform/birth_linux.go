package platform

import (
	"os"
	"strconv"
	"strings"
	"sync"
)

var bootID = sync.OnceValue(func() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
})

// ProcessBirth names the running program with this number: when it started, counted from the machine's start, and which
// start of the machine that was. A number is given out again once its program is gone, but never with the same birth. It
// stays the same when the program replaces itself (exec). "" when no program with this number runs (one that has ended
// and was not collected by its parent does not run), or when that cannot be told.
func ProcessBirth(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil || bootID() == "" {
		return ""
	}
	s := string(b)
	f := strings.Fields(s[strings.LastIndexByte(s, ')')+1:]) // the name before it may hold anything
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return ""
	}
	return f[19] + "." + bootID()
}
