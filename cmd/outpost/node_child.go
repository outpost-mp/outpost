package main

import (
	"os/exec"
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
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &child{n: n, cmd: cmd, how: how, exited: make(chan struct{})}
	go func() {
		c.err = cmd.Wait()
		close(c.exited)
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

// kill ends the program without asking and returns once it has ended (see stop).
func (c *child) kill() bool {
	if c.how.group {
		killProcGroup(c.cmd) // also what the program started and left behind
	}
	_ = c.cmd.Process.Kill()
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
