package main

// Which program the Windows launchers (the service and the per-user launcher) start. Normally the newest
// copy in agent/. When that file cannot be started at all (antivirus blocks it, or it was damaged by a power
// cut) the update trial cannot help, because it counts starts inside a program that never runs. So the
// launcher itself counts: after launchTries failed starts in a row it takes the next older copy.
// A program that starts and then ends is the trial's business, not this file's.
// Linux and macOS go on with the running version by themselves when a copy cannot be started (execTo).

import (
	"log"
	"os"
	"slices"
	"time"
)

const (
	launchTries     = 3
	launchRetryWait = 5 * time.Second
)

type startPicker struct {
	agentDir string
	self     string // the launcher's own program
	fails    map[string]int
	note     string // the fallback last reported to the controller ("" while the first choice runs)
}

func newStartPicker(agentDir string) *startPicker {
	self, _ := os.Executable()
	return &startPicker{agentDir: agentDir, self: self, fails: map[string]int{}}
}

// candidates lists what may be started, best first: the version selectTarget chooses (it honours a
// rollback), then older trusted copies, newest first, then the launcher's own program.
func (p *startPicker) candidates() []agentCopy {
	self := agentCopy{p.self, Version}
	first, ok := newestCopy(p.agentDir)
	if !ok {
		first = self
	}
	out := []agentCopy{first}
	rest := append(trustedCopies(installedCopies(p.agentDir)), self)
	slices.SortStableFunc(rest, func(a, b agentCopy) int { return compareVersions(b.version, a.version) })
	for _, c := range rest {
		if c.path != first.path && compareVersions(c.version, first.version) <= 0 {
			out = append(out, c)
		}
	}
	if compareVersions(self.version, first.version) > 0 {
		out = append(out, self) // rolled back to an older version than the launcher: only when nothing else starts
	}
	return out
}

// next is the program to start now. ok is false when every one of them has failed; the count then begins again.
func (p *startPicker) next() (c agentCopy, ok bool) {
	all := p.candidates()
	for i, c := range all {
		if p.fails[c.path] >= launchTries {
			continue
		}
		if i == 0 {
			p.dropNote()
			return c, true
		}
		msg := "Outpost " + all[0].version + " could not be started on this machine, so this node runs " + c.version +
			" instead. Antivirus may have blocked the program, or its file is damaged. Install the update again, or see node.log."
		if note := all[0].version + "\n" + msg; note != p.note { // once, not at each later start of the same copy
			p.note = note
			log.Printf("launcher: %s", msg)
			noteTrialFailed(p.agentDir, note) // the older version reports it to the controller
		}
		return c, true
	}
	clear(p.fails)
	p.dropNote()
	return all[0], false
}

// dropNote takes back a fallback that no program has reported yet: the first choice is being started after
// all, and it would report itself as the version that failed.
func (p *startPicker) dropNote() {
	if b, err := os.ReadFile(trialFailedPath(p.agentDir)); p.note != "" && err == nil && string(b) == p.note {
		os.Remove(trialFailedPath(p.agentDir))
	}
	p.note = ""
}

// failed counts a start that did not happen (the program never ran).
func (p *startPicker) failed(c agentCopy) { p.fails[c.path]++ }

// started ends the count: only failures in a row make the launcher give a copy up.
func (p *startPicker) started(c agentCopy) { delete(p.fails, c.path) }

// reset forgets the failures: an update was installed or a restart was asked for, so the newest copy gets
// its chance again.
func (p *startPicker) reset() { clear(p.fails) }
