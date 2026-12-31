package main

import (
	"log"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// child is one server program the node started and keeps running: the chat model's llama-server, a small model
// server, sd-server, the lending server, vLLM. Its manager (llamaMgr, embedMgr, ...) decides what runs, when it is
// ready and whether it is started again. What is the same for all of them is here, once:
//
//   - the only Wait: exec.Cmd.Wait may be called once for a process, and a second call never returns. Everything else
//     waits for exited;
//   - "is the node leaving?" before the start (startChild) and again when the manager makes the program known (keep).
//     stopServers sets the flag before it stops the managers, so a program is either known in time to be stopped or
//     not kept at all;
//   - the stop, which returns when the program has ended.
//
// A program that is not kept must be ended with kill. A manager lets go of its child as soon as it notices the end: the
// number of a process group whose last member is gone can be given to another one, and stop would then end that. TestChildProgramsFollowTheRules holds the managers to this.
type child struct {
	n      *Node
	cmd    *exec.Cmd
	how    childStop
	exited chan struct{} // closed when the program has ended
	err    error         // how it ended; read it only after exited is closed
	untie  func()        // forgets what tieServer noted; called when it has ended
}

// childStop is how a program is stopped.
type childStop struct {
	ask    time.Duration // how long it may take to end after it was asked to; 0: it is killed at once
	group  bool          // it has a process group of its own (setProcGroup), and whatever is left of that is ended with it
	giveUp time.Duration // how long to wait for a killed program that is stuck in the kernel; 0: for as long as it takes
}

// startChild starts cmd and waits for its end in the background. The caller makes it known under its own lock, after
// keep said yes in that same locked step.
func (n *Node) startChild(cmd *exec.Cmd, how childStop) (*child, error) {
	if err := n.leavingErr(); err != nil {
		return nil, err
	}
	cmd.WaitDelay = childWaitDelay // the wait does not hang on an output pipe that something it started keeps open
	c := &child{n: n, cmd: cmd, how: how, exited: make(chan struct{})}
	if err := n.kids.start(c); err != nil {
		return nil, err
	}
	go func() {
		c.err = cmd.Wait()
		close(c.exited)
		n.kids.gone(c)
	}()
	return c, nil
}

// keep says whether the program may be made known to its manager. Ask it in the locked step that does so, and kill
// the program (after the unlock) when it returns an error: the node began to leave while the program started, and its
// stop of this manager may have passed.
func (c *child) keep() error { return c.n.leavingErr() }

// ended says whether the program has ended.
func (c *child) ended() bool {
	select {
	case <-c.exited:
		return true
	default:
		return false
	}
}

// stop asks the program to end, kills it when it does not, and returns once it has ended. It reports false for one
// that did not end in the time it was given (giveUp). No program (nil) is one that has ended.
func (c *child) stop() bool {
	if c == nil || c.cmd.Process == nil {
		return true
	}
	if c.how.ask > 0 {
		if c.how.group {
			termProcGroup(c.cmd)
		} else {
			_ = c.cmd.Process.Signal(osInterrupt())
		}
		select {
		case <-c.exited:
			if !c.how.group {
				return true
			}
		case <-time.After(c.how.ask):
		}
	}
	return c.kill()
}

// lastChild is the program a manager stopped last. A stop lets go of its program first and then ends it, which can take
// a while (llama-server saves the chats' caches): for others there is no program in that time, while its memory is
// still in use. Whoever needs that memory, or needs the program gone, calls wait.
type lastChild struct{ p atomic.Pointer[child] }

// set is called in the locked step that takes c away from its manager.
func (l *lastChild) set(c *child) {
	if c != nil {
		l.p.Store(c)
	}
}

// wait returns once that program has ended, and says whether it had to wait for it. It goes on without a program that
// does not end in endingLimit, and the next caller does not wait for that one again.
func (l *lastChild) wait() bool {
	c := l.p.Load()
	if c == nil || c.cmd.Process == nil || c.ended() {
		return false
	}
	select {
	case <-c.exited:
	case <-time.After(endingLimit):
		log.Printf("a model server (pid %d) that was being stopped has not ended; going on without it", c.cmd.Process.Pid)
		l.forget(c)
	}
	return true
}

// forget is for a stop that gave up on its program: nobody waits for that one a second time.
func (l *lastChild) forget(c *child) { l.p.CompareAndSwap(c, nil) }

// endingLimit is well above the longest stop: llama-server's (kvStopBudget and llamaStop) and vLLM's (vllmStop) take
// 35 seconds at most, and before either there is a heartbeat, which a dead connection can hold up, or a large chat
// cache that is written to a slow disk. A variable for the tests.
var endingLimit = 90 * time.Second

// kill ends the program without asking and returns once it has ended (see stop).
func (c *child) kill() bool {
	killProgram(c.cmd, c.how.group) // with a group: also what the program started and left behind
	if c.how.giveUp == 0 {
		<-c.exited
		return true
	}
	select {
	case <-c.exited:
		return true
	case <-time.After(c.how.giveUp):
		return false
	}
}

// exitText says how a server program ended, to be put right after "llama-server stopped while loading" and the like:
// the way it ended, the last k lines it printed, and what that usually means. A program that dies at its first
// instruction prints nothing, and the person then read only "stopped while loading: ".
func exitText(err error, out string, k int) string {
	how := "exit status 0"
	if err != nil {
		how = err.Error()
	}
	said := lastSaid(out, k)
	if said == "" {
		said = ", and it printed nothing"
	}
	return " (" + how + ")" + said + cpuNote(err)
}

// lastSaid is ": " and the last k lines of out, "" when there are none.
func lastSaid(out string, k int) string {
	if strings.TrimSpace(out) == "" {
		return ""
	}
	return ": " + lastLines(beforeTrace(out), k)
}

// traceLine is how llama.cpp's stack trace after a crash begins, with or without a debugger on the machine.
var traceLine = regexp.MustCompile(`^(WARNING: (Using native backtrace|GGML_BACKTRACE_LLDB)|\[New LWP |\[Thread debugging |\(lldb\) |\* thread #|#0 +0x|\d+ +\S+ +0x[0-9a-f]{4,} |\S+\([^)]*\) ?\[0x[0-9a-f]+\])`)

// beforeTrace is out without llama.cpp's stack trace: the trace is long and says nothing to a person, and the line
// that names the fault stands before it. What a C++ library writes after the trace about an uncaught error is kept. out
// is returned whole when there is no trace, or nothing before it.
func beforeTrace(out string) string {
	lines := strings.Split(out, "\n")
	at := slices.IndexFunc(lines, traceLine.MatchString)
	if at < 0 || strings.TrimSpace(strings.Join(lines[:at], "")) == "" {
		return out
	}
	kept := lines[:at:at]
	for _, l := range lines[at:] {
		if strings.HasPrefix(l, "libc++abi:") || strings.HasPrefix(l, "terminate called") || strings.HasPrefix(l, "  what():") {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

// cpuNote is what to tell the person when a program ended because the processor does not know one of its instructions.
func cpuNote(err error) string {
	if err == nil {
		return ""
	}
	how := strings.ToLower(err.Error())
	if !strings.Contains(how, "illegal instruction") && !strings.Contains(how, "0xc000001d") { // Linux and macOS, Windows
		return ""
	}
	note := ". This usually means that this node's processor lacks an instruction set the program needs, such as AVX2"
	if runtime.GOOS == "darwin" { // the one system with a build for such processors (nodeVariant)
		return note + ". For chat models Outpost has a build for such Macs: restart the node on the latest Outpost, and the controller installs it on the next load"
	}
	return note + ". In a virtual machine, set its processor type to \"host\"; otherwise use another node"
}
