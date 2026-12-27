//go:build !windows

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestNodeEndHelper is the node that the tests below stop: a process of its own with real server programs, which hold
// its standard output. It is not a test by itself.
func TestNodeEndHelper(t *testing.T) {
	how := os.Getenv("OUTPOST_TEST_NODE_END")
	if how == "" {
		t.Skip("run by the tests of node_end.go")
	}
	n := &Node{dataDir: t.TempDir(), stats: newStatSampler()}
	n.kids.notes = os.Getenv("OUTPOST_TEST_NODE_NOTES")
	n.workRoot = filepath.Join(n.dataDir, "work")
	n.llama, n.embed, n.speech, n.rerank, n.decide = newLlamaMgr(n), newEmbedMgr(n), newSpeechMgr(n), newRerankMgr(n), newDecideMgr(n)
	n.sd, n.rpc, n.vllm = newSDMgr(n), newRPCMgr(n), newVLLMMgr(n)
	start := func(how childStop, script string) *child {
		cmd := exec.Command("sh", "-c", script)
		cmd.Stdout = os.Stdout
		if how.group {
			setProcGroup(cmd)
			cmd.Cancel = nil
		}
		c, err := n.startChild(cmd, how)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	const sleep = "exec sleep 300"
	n.llama.srv, n.embed.srv = start(llamaStop, sleep), start(smallStop, sleep)
	n.sd.srv, n.rpc.srv = start(sdStop, sleep), start(rpcStop, sleep)
	vllm := "sleep 300 & wait" // with a worker
	switch how {
	case "deaf", "deaf-quick":
		vllm = "trap '' TERM; echo deaf; while :; do sleep 0.05; done"
		vllmStop.ask = time.Minute
		if how == "deaf-quick" {
			signalEndLimit = time.Second
		}
	case "stopping": // its manager has let go of it, and is waiting for its end
		ready := filepath.Join(n.dataDir, "deaf")
		c := start(childStop{ask: time.Minute}, "trap '' TERM; : > '"+ready+"'; while :; do sleep 0.05; done")
		waitFor(t, func() bool { return fileExists(ready) }) // the trap is set
		go c.stop()
	}
	n.vllm.srv = start(vllmStop, vllm)
	n.watchStopSignals()
	switch how {
	case "failed-restart":
		n.replaceProcess(func() {})
	case "restart-after-signal":
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		// kill can return before the signal is here. One that comes later than this is no concern of ours: the system
		// hands it to the program that takes this one's place.
		waitFor(t, func() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.updating })
		n.replaceProcess(func() { fmt.Println("replaced") })
	case "quit":
		go n.end(false, endLimit, func() { os.Exit(exitQuit) })
	}
	fmt.Println("ready")
	time.Sleep(time.Minute)
	os.Exit(1)
}

type endingNode struct {
	cmd *exec.Cmd
	out *bufio.Reader
	r   *os.File
}

func startEndingNode(t *testing.T, how string, wantLines ...string) *endingNode {
	t.Helper()
	return startEndingNodeIn(t, "", how, wantLines...)
}

// startEndingNodeIn is startEndingNode for a node that keeps its notes of running servers in the folder notes.
func startEndingNodeIn(t *testing.T, notes, how string, wantLines ...string) *endingNode {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestNodeEndHelper$")
	cmd.Env = append(os.Environ(), "OUTPOST_TEST_NODE_END="+how, "OUTPOST_TEST_NODE_NOTES="+notes)
	cmd.Stdout = w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); r.Close() })
	e := &endingNode{cmd: cmd, out: bufio.NewReader(r), r: r}
	_ = r.SetReadDeadline(time.Now().Add(testPatience))
	for left := len(wantLines); left > 0; {
		line, err := e.out.ReadString('\n')
		if err != nil {
			t.Fatalf("the node did not come up: %v", err)
		}
		for _, l := range wantLines {
			if strings.TrimSpace(line) == l {
				left--
			}
		}
	}
	return e
}

// ended waits for the node and for every program it started, and returns how the node ended and what they printed.
func (e *endingNode) ended(t *testing.T) (syscall.WaitStatus, string) {
	t.Helper()
	_ = e.r.SetReadDeadline(time.Now().Add(testPatience))
	rest, err := io.ReadAll(e.out) // ends when nobody holds the other end any more
	if err != nil {
		t.Fatalf("a program that the node started outlived it (or the node still runs): %v", err)
	}
	var ee *exec.ExitError
	if err := e.cmd.Wait(); err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return e.cmd.ProcessState.Sys().(syscall.WaitStatus), string(rest)
}

func TestNodeEndsItsServersOnASignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		if signal.Ignored(sig) {
			continue // these tests run under nohup
		}
		t.Run(sig.String(), func(t *testing.T) {
			e := startEndingNode(t, "plain", "ready")
			_ = e.cmd.Process.Signal(sig)
			if st, _ := e.ended(t); !st.Signaled() || st.Signal() != sig {
				t.Errorf("the node ended with %v, want by the signal itself, as its service manager expects", st)
			}
		})
	}
}

func TestNodeEndKillsWhatDoesNotStop(t *testing.T) {
	from := time.Now()
	e := startEndingNode(t, "deaf-quick", "ready", "deaf") // its time runs out
	_ = e.cmd.Process.Signal(syscall.SIGTERM)
	e.ended(t)

	e = startEndingNode(t, "deaf", "ready", "deaf") // the person asks twice
	_ = e.cmd.Process.Signal(syscall.SIGTERM)
	stop := make(chan struct{})
	go func() { // again and again: when the node counts from is not known here
		for {
			select {
			case <-stop:
				return
			case <-time.After(impatience / 2):
				_ = e.cmd.Process.Signal(syscall.SIGTERM)
			}
		}
	}()
	e.ended(t)
	close(stop)

	e = startEndingNode(t, "stopping", "ready") // no manager knows it any more
	_ = e.cmd.Process.Signal(syscall.SIGTERM)
	e.ended(t)
	if d := time.Since(from); d > 50*time.Second {
		t.Errorf("took %s: something was waited for to its end", d)
	}
}

// An update or a restart that is under way when the signal comes must not bring the node back.
func TestStoppedNodeIsNotReplaced(t *testing.T) {
	st, out := startEndingNode(t, "restart-after-signal").ended(t)
	if strings.Contains(out, "replaced") || !st.Signaled() {
		t.Errorf("the node was replaced after it was told to stop (%v): %q", st, out)
	}
	e := startEndingNode(t, "failed-restart", "ready") // it goes on, and still hears a signal
	_ = e.cmd.Process.Signal(syscall.SIGTERM)
	e.ended(t)
}

func TestQuitEndsServers(t *testing.T) {
	if st, _ := startEndingNode(t, "quit").ended(t); st.ExitStatus() != exitQuit {
		t.Errorf("ended with %v, want exit code %d", st, exitQuit)
	}
}

// Nothing is started once killAll was there, and a model server that ends with the node is not a crash.
func TestNothingStartsAfterKillAll(t *testing.T) {
	n := &Node{}
	c := testChild(t, n, llamaStop, "exec sleep 300")
	n.kids.killAll()
	if !c.ended() {
		t.Error("the program still runs")
	}
	if _, err := n.startChild(exec.Command("true"), llamaStop); !errors.Is(err, errLeaving) {
		t.Errorf("started after killAll: %v", err)
	}
	n.noteCrash("before")
	n.leaving.Store(true)
	n.noteCrash("while leaving")
	if n.crashes != 1 {
		t.Errorf("%d crashes counted, want 1", n.crashes)
	}
}
