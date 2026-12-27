package main

// Why a node misbehaves, node side: how long the program and the machine have been up, how the last connection
// ended, how often a model server died, and how often the system killed something for lack of memory. A node
// that dropped out cannot explain itself at that moment, so it does when it is back (Hello) and in heartbeats.

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"outpost/internal/platform"
)

// linkDown is why the node is not connected, or was not. Guarded by Node.mu.
type linkDown struct {
	ended    string    // how the last connection to the controller ended
	failed   string    // why it could not be made again
	problem  string    // why connecting fails, when the tray can help (node_lnp.go)
	lnpAsked time.Time // last time the macOS Local Network prompt was requested
}

var (
	procStarted    = time.Now()
	machineAtStart = platform.MachineUptime()
	procRunID      = randHex(8) // tells the controller whether this program restarted
)

// uptimes are whole seconds, at least 1, since this program and the machine started; the machine's is 0 when unknown.
func uptimes() (proc, machine int64) {
	up := time.Since(procStarted)
	if m := platform.MachineUptime(); m > 0 {
		machine = max(1, int64(m.Seconds()))
		if machineAtStart > 0 { // counts the time a machine was suspended, which Go's clock does not
			up = max(up, m-machineAtStart)
		}
	}
	proc = max(1, int64(up.Seconds()))
	return proc, machine
}

// oomKills is how many programs the kernel has killed for lack of memory since the machine started. Linux only
// (0 elsewhere). In a container it is the host's count. A user-space killer such as systemd-oomd is not in it.
func oomKills() uint64 { return oomKillCount.get()() }

var oomKillCount = swappableOf(func() uint64 {
	if runtime.GOOS != "linux" {
		return 0
	}
	b, err := os.ReadFile("/proc/vmstat")
	if err != nil {
		return 0
	}
	return parseOOMKills(string(b))
})

func parseOOMKills(vmstat string) uint64 {
	for _, line := range strings.Split(vmstat, "\n") {
		if v, ok := strings.CutPrefix(line, "oom_kill "); ok {
			n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			return n
		}
	}
	return 0
}

// noRAMText is what became of a model server that the kernel ended for lack of memory.
const noRAMText = "the machine ran out of memory and its system killed the model server: load a smaller model, or this one with a smaller context"

// killedForMemory says whether a program that ended with err was killed because the machine ran out of memory:
// it was killed from outside and the kernel's count went up since before (its oomKills at the start).
func killedForMemory(err error, before uint64) bool {
	return err != nil && strings.Contains(err.Error(), "signal: killed") && oomKills() > before
}

// noteCrash counts a model server that ended without being asked to. Call it without n.mu held.
func (n *Node) noteCrash(what string) {
	if n.leavingErr() != nil {
		return // it was stopped together with the node: Ctrl+C and a service manager's stop reach both
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.crashes++
	n.lastCrash = clipAudit(what, nodeEventsErrMax)
}

// noteLink remembers how the connection to the controller ended (welcomed) or why it could not be made again,
// for the next hello.
func (n *Node) noteLink(welcomed bool, err error) {
	if err == nil {
		return
	}
	text := clipAudit(advised(linkErr(err)), nodeEventsErrMax/2)
	n.mu.Lock()
	defer n.mu.Unlock()
	if welcomed {
		n.down.ended, n.down.failed = text, ""
	} else {
		n.down.failed = text
	}
}

// linkStory is noteLink's record as one line, "" when this run has not lost a connection yet.
func (n *Node) linkStory() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.down.ended == "":
		return n.down.failed
	case n.down.failed == "" || n.down.failed == n.down.ended:
		return n.down.ended
	}
	return n.down.ended + "; then, trying again: " + n.down.failed
}
