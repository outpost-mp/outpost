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
// Nothing here can help when the node crashes or is killed outright (kill -9, or the system is out of memory): see
// node_leftovers_unix.go and node_leftovers_windows.go.

// How long a node may take to end before whatever still runs is killed. What takes longest is saving the chats' caches
// (kvStopBudget) and a vLLM that does not listen (vllmStop).
const (
	endLimit      = 60 * time.Second // below the 90 seconds after which systemd kills everything
	endLimitLocal = 12 * time.Second // the controller kills its built-in node after 15 (runLocalNodeOnce)
	endSweepWait  = time.Second      // for the last look at the work folder: the time to end can be over by then
)

// end stops everything this node runs, and then this process with exit. It does not return. Whoever comes second waits
// here until the first one has ended the process.
func (n *Node) end(forgetLending bool, limit time.Duration, exit func()) {
	n.endMu.Lock() // never given back: replaceProcess must not start the node again
	done := make(chan struct{})
	go func() { n.stopEverything(forgetLending); close(done) }()
	select {
	case <-done:
	case <-time.After(max(limit-endSweepWait, limit/2)): // the last look at the work folder comes out of the same time
		log.Printf("the node could not stop everything within %s; killing what is left", limit)
	}
	swept := make(chan struct{})
	go func() { n.sweepWorkRoot(); close(swept) }() // jobs that ended since stopEverything looked, or all when it had no time for that
	n.kids.killAll()                                // also one that somebody else is still stopping
	select {
	case <-swept:
	case <-time.After(endSweepWait):
		log.Printf("the work folder is not empty yet; the node deletes the rest at its next start")
	}
	_ = os.Remove(controlPath(n.dataDir))
	exit()
	select {} // exit ends the process
}

func (n *Node) stopEverything(forgetLending bool) {
	n.mu.Lock()
	n.updating, n.restarting = true, true // no new jobs, and those that are cut off can go to another node
	n.mu.Unlock()
	n.leaving.Store(true) // now, not only in stopServers: a server that ends meanwhile must not be started again
	n.cancelAll()
	n.waitJobsEnd()
	n.sweepWorkRoot() // before the model servers, which can take all the time there is
	n.stopServers(forgetLending)
	for i := 0; i < 50 && n.tuning(); i++ { // the benchmark program of a tuning run is killed by the run itself
		time.Sleep(100 * time.Millisecond)
	}
	n.connMu.Lock()
	if n.conn != nil {
		n.conn.CloseNow()
	}
	n.connMu.Unlock()
}

// stopSignals is the watch for signals that ask this process to end.
type stopSignals struct {
	mu    sync.Mutex
	ch    chan os.Signal
	idle  chan struct{} // closed when the watch ended without a signal
	taken bool          // a signal came: the node is ending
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
		n.leaving.Store(true) // before all else: Ctrl+C and systemd stop the model servers too, which is no crash
		n.sigs.mu.Lock()
		n.sigs.taken = true
		n.sigs.mu.Unlock()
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
	ch, idle, taken := n.sigs.ch, n.sigs.idle, n.sigs.taken
	n.sigs.mu.Unlock()
	if taken {
		select {} // the watch goes on, for a second signal
	}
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
	mu       sync.Mutex
	m        map[*child]bool
	notes    string // where the notes for the next node are (node_leftovers_unix.go); set before the first start
	starting int    // programs being started right now, not in m yet
	closed   bool   // killAll was there: nothing is started any more
}

// start starts c's program and remembers it until it has ended. One that was being started when killAll came is killed
// here, and killAll waits for that.
func (s *childSet) start(c *child) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errLeaving
	}
	s.starting++
	s.mu.Unlock()
	err := c.cmd.Start() // without the lock: it hangs when the program is on a disk that does not answer
	if err == nil {
		c.untie = tieServer(s.notes, c.cmd.Process.Pid, c.how.group)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starting--
	if err != nil {
		return err
	}
	if s.closed {
		killProgram(c.cmd, c.how.group)
		go func() { _ = c.cmd.Wait(); c.untie() }() // the only Wait: the caller gets no child
		return errLeaving
	}
	if s.m == nil {
		s.m = map[*child]bool{}
	}
	s.m[c] = true
	return nil
}

func (s *childSet) gone(c *child) {
	c.untie()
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
	for c := range s.m {
		if !c.ended() {
			killProgram(c.cmd, c.how.group)
		}
	}
	s.mu.Unlock()
	for end := time.Now().Add(killWait); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		left := len(s.m) + s.starting
		s.mu.Unlock()
		if left == 0 {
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
