package main

import (
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// rigsOfTest holds the controllers of each test that endWorkAtCleanup was asked about.
var rigsOfTest sync.Map // *testing.T -> *[]*Controller

// endWorkAtCleanup ends what the controller still does before the test's temporary folder is removed. The controller
// starts much work that nothing waits for (a finished task's report to its chat, what follows an answer), and a save
// from it that lands during the removal fails the test with "directory not empty". The shared rigs call it where they
// make the controller, so no test has to know what it set going. Call it after the rig's first t.TempDir(): cleanups
// run last first, so this one runs after the test's own and before the folder goes. A test with several rigs waits
// once, after all of them.
func endWorkAtCleanup(t *testing.T, c *Controller) {
	t.Helper()
	if list, ok := rigsOfTest.Load(t); ok {
		*list.(*[]*Controller) = append(*list.(*[]*Controller), c)
		return
	}
	rigs := &[]*Controller{c}
	rigsOfTest.Store(t, rigs)
	before := map[string]bool{}
	for id := range goroutines() {
		before[id] = true
	}
	t.Cleanup(func() {
		rigsOfTest.Delete(t)
		var tasks []*Task
		for _, c := range *rigs {
			if lockWithin(&c.mu, time.Second) { // a test of a crash may leave it held: then there is nothing to ask for
				for _, tk := range c.tasks {
					tasks = append(tasks, tk)
				}
				c.mu.Unlock()
			}
		}
		for _, tk := range tasks {
			tk.retire()
		}
		threadReports.Lock() // a report still to be posted: its timer would write after the wait below
		for id, b := range threadReports.m {
			if slices.Contains(*rigs, b.c) {
				delete(threadReports.m, id)
			}
		}
		threadReports.Unlock()
		var left []string
		for end := time.Now().Add(testPatience); ; time.Sleep(time.Millisecond) {
			for _, c := range *rigs {
				endJobs(c) // the stand-in nodes are gone by now: nothing would answer them
			}
			endWatches() // one that lived on would read what the next test sets, like ciPoll
			left = left[:0]
			for id, stack := range goroutines() {
				if !before[id] && runsOurCode(stack) {
					left = append(left, stack)
				}
			}
			if len(left) == 0 {
				return
			}
			if time.Now().After(end) {
				break
			}
		}
		slices.Sort(left)
		t.Errorf("still at work after the test:\n%s", strings.Join(left, "\n\n"))
	})
}

func endJobs(c *Controller) {
	if !c.mu.TryLock() {
		return // asked again in a moment
	}
	defer c.mu.Unlock()
	for _, j := range c.jobs {
		if j.active() {
			c.finishJobLocked(j, "lost", errf("lost", true, "the test has ended"))
		}
	}
}

// watchesWake is closed to end every wait of a watch on a task's checks or base branch.
var (
	watchesMu   sync.Mutex
	watchesWake = make(chan struct{})
)

// sleepOrEndWatches is ciSleep in the tests.
func sleepOrEndWatches(d time.Duration) {
	watchesMu.Lock()
	wake := watchesWake
	watchesMu.Unlock()
	select {
	case <-time.After(d):
	case <-wake:
	}
}

// endWatches tells every watch to end: it does when what it watches is no longer noted in ciWatching.
func endWatches() {
	ciWatching.Range(func(id, _ any) bool { ciWatching.Delete(id); return true })
	watchesMu.Lock()
	defer watchesMu.Unlock()
	close(watchesWake)
	watchesWake = make(chan struct{})
}

// goroutines maps the number of each goroutine there is to its stack.
func goroutines() map[string]string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	out := map[string]string{}
	for _, s := range strings.Split(string(buf), "\n\n") {
		if f := strings.Fields(s); len(f) > 1 {
			out[f[1]] = s
		}
	}
	return out
}

// endlessLoops run for as long as their controller has something to watch and have no end a test could wait for.
var endlessLoops = []string{".msgLoop("}

// runsOurCode reports whether a function of the program is on the stack. A stand-in's function (a _test.go file) does
// not count, and neither does "created by": a server or a connection runs until the test closes it.
func runsOurCode(stack string) bool {
	if slices.ContainsFunc(endlessLoops, func(f string) bool { return strings.Contains(stack, f) }) {
		return false
	}
	lines := strings.Split(stack, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "outpost/cmd/outpost.") && i+1 < len(lines) && !strings.Contains(lines[i+1], "_test.go:") {
			return true
		}
	}
	return false
}

func lockWithin(mu interface{ TryLock() bool }, d time.Duration) bool {
	for end := time.Now().Add(d); !mu.TryLock(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			return false
		}
	}
	return true
}
