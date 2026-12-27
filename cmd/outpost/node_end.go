package main

import (
	"log"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"time"
)

// How a node ends: Quit from the tray icon, a stop signal (kill, Ctrl+C, a closed terminal, a service manager's stop)
// and, for the built-in node, the controller that closes its pipe. All of them go through Node.end, because a server
// program the node leaves behind keeps its memory, and the graphics card's, until somebody finds it: nobody knows its
// port or its key any more. systemd clears up after a service by itself; launchd does so only for programs in the
// node's own process group (the picture server and vLLM have their own), and for a node started by hand nobody does.
//
// Nothing here can help when the node is killed outright (kill -9, or the system is out of memory).

// How long a node may take to end before whatever still runs is killed. What takes longest is saving the chats' caches
// (kvStopBudget) and a vLLM that does not listen (vllmStop).
const (
	endLimit      = 60 * time.Second // below the 90 seconds after which systemd kills everything
	endLimitLocal = 12 * time.Second // the controller kills its built-in node after 15 (runLocalNodeOnce)
)

// end stops everything this node runs, and then this process with exit. It does not return. Whoever comes second waits
// here until the first one has ended the process.
func (n *Node) end(forgetLending bool, limit time.Duration, exit func()) {
	n.endMu.Lock() // never given back: replaceProcess must not start the node again
	done := make(chan struct{})
	go func() { n.stopEverything(forgetLending); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		log.Printf("the node could not stop everything within %s; killing what is left", limit)
	}
	n.kids.killAll() // also one that somebody else is still stopping
	_ = os.Remove(controlPath(n.dataDir))
	exit()
	select {} // exit ends the process
}

func (n *Node) stopEverything(forgetLending bool) {
	n.mu.Lock()
	n.updating, n.restarting = true, true // no new jobs, and those that are cut off can go to another node
	n.mu.Unlock()
	n.leaving.Store(true) // now, not only in stopServers: Ctrl+C reaches the model servers too, and they must not be started again
	n.cancelAll()
	n.waitJobsEnd()
	n.stopServers(forgetLending)
	for i := 0; i < 50 && n.tuning(); i++ { // the benchmark program of a tuning run is killed by the run itself
		time.Sleep(100 * time.Millisecond)
	}
	n.connMu.Lock()
	if n.conn != nil {
		n.conn.CloseNow()
	}
	n.connMu.Unlock()
	n.sweepWorkRoot()
}

// stopSignals is the watch for signals that ask this process to end.
type stopSignals struct {
	mu   sync.Mutex
	ch   chan os.Signal
	idle chan struct{} // closed when the watch ended without a signal
}

// impatience is how long after a stop signal another one means "now". `timeout` sends its signal twice at once.
const impatience = time.Second

// watchStopSignals ends the node cleanly when it is told to stop. A second signal kills what is left at once.
func (n *Node) watchStopSignals() {
	var sigs []os.Signal
	for _, s := range endSignals {
		if !signal.Ignored(s) { // nohup, or a shell that started this in the background: it stays ignored
			sigs = append(sigs, s)
		}
	}
	if len(sigs) == 0 {
		return // Notify without a list means every signal
	}
	ch, idle := make(chan os.Signal, 4), make(chan struct{})
	n.sigs.mu.Lock()
	n.sigs.ch, n.sigs.idle = ch, idle
	n.sigs.mu.Unlock()
	signal.Notify(ch, sigs...)
	go func() {
		sig, ok := <-ch
		if !ok {
			close(idle)
			return
		}
		first := time.Now()
		log.Printf("received %s: stopping this node's work and its model servers", sig)
		trialStopped(n.agentDir()) // a stop is no failed start (update_trial.go)
		limit := signalEndLimit
		if n.local {
			limit = min(limit, endLimitLocal)
		}
		go n.end(false, limit, func() { endBySignal(sig) })
		for again := range ch {
			if time.Since(first) >= impatience {
				log.Printf("received %s again: killing what is left", again)
				n.kids.killAll()
				endBySignal(again)
			}
		}
	}()
}

// dropStopSignals gives the signals back to the system, so that the next one ends this process at once. When one came
// in already, it does not return: the node is ending.
func (n *Node) dropStopSignals() {
	n.sigs.mu.Lock()
	ch, idle := n.sigs.ch, n.sigs.idle
	n.sigs.ch, n.sigs.idle = nil, nil
	n.sigs.mu.Unlock()
	if ch == nil {
		return
	}
	signal.Stop(ch) // nothing is sent to ch after this
	close(ch)
	<-idle
}

// replaceProcess calls start, which puts another program in the place of this process (an update, a rollback, a
// restart) and returns only when that failed. Call stopServers first: a signal that comes from here on ends the process,
// or the new program, at once. A node that was told to stop before is not replaced: the new program would know nothing of
// the signal, and go on.
func (n *Node) replaceProcess(start func()) {
	n.dropStopSignals()
	n.endMu.Lock()
	start()
	n.endMu.Unlock()
	n.watchStopSignals()
}

// childSet is every server program of the node that has not ended, also one its manager has let go of.
type childSet struct {
	mu     sync.Mutex
	m      map[*child]bool
	closed bool // killAll was there: nothing is started any more
}

// start starts c's program and remembers it until it has ended. Both are one locked step, so killAll misses none.
func (s *childSet) start(c *child) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errLeaving
	}
	if err := c.cmd.Start(); err != nil {
		return err
	}
	if s.m == nil {
		s.m = map[*child]bool{}
	}
	s.m[c] = true
	return nil
}

func (s *childSet) gone(c *child) {
	s.mu.Lock()
	delete(s.m, c)
	s.mu.Unlock()
}

// killWait is how long killAll waits for the programs it killed: one stuck in the kernel must not keep the node here.
const killWait = 2 * time.Second

// killAll kills every program that still runs. The node is about to end: nothing can be started after it.
func (s *childSet) killAll() {
	s.mu.Lock()
	s.closed = true
	var left []*child
	for c := range s.m {
		if c.ended() {
			continue
		}
		left = append(left, c)
		killProgram(c.cmd, c.how.group)
	}
	s.mu.Unlock()
	end := time.After(killWait)
	for _, c := range left {
		select {
		case <-c.exited:
		case <-end:
			return
		}
	}
}

// killProgram kills cmd, with its process group when it has one of its own.
func killProgram(cmd *exec.Cmd, group bool) {
	if group {
		killProcGroup(cmd)
	}
	_ = cmd.Process.Kill()
}
