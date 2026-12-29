package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The janitor measures a workspace before it deletes it, which takes a while for a big one. A command that takes the
// workspace into use meanwhile keeps its files.
func TestWorkspaceUsedWhileMeasuredStays(t *testing.T) {
	n := workNode(t)
	file := filepath.Join(n.wsDir("ws_1"), "a.txt")
	if err := os.MkdirAll(n.wsDir("ws_1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := func() time.Time { return time.Now().Add(workspaceTTL + time.Minute) }
	n.wsLastUsed["ws_1"] = time.Now()
	var release func()
	n.wsMeasured = func(id string) { release = n.holdWorkspace(id) }
	n.closeIdleWorkspace("ws_1", later)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("deleted under the command that had just taken it: %v", err)
	}
	release()

	n.wsLastUsed["ws_1"] = time.Now().Add(-workspaceTTL - time.Minute)
	n.wsMeasured = func(string) { n.holdWorkspace("ws_1")() } // a short one, over again: used just now
	n.closeIdleWorkspace("ws_1", time.Now)
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("deleted right after a command: %v", err)
	}

	n.wsMeasured = nil
	n.closeIdleWorkspace("ws_1", later)
	if _, err := os.Stat(n.wsDir("ws_1")); !os.IsNotExist(err) || n.workspaceCount() != 0 {
		t.Errorf("an idle one stays: %v, %d on the list", err, n.workspaceCount())
	}
}

// A command that comes while its workspace is being deleted waits for that and begins in an empty one.
func TestHoldWaitsForTheJanitor(t *testing.T) {
	n := workNode(t)
	gone := make(chan struct{})
	n.wsClosing = map[string]chan struct{}{"ws_1": gone}
	held := make(chan func())
	go func() { held <- n.holdWorkspace("ws_1") }()
	select {
	case <-held:
		t.Fatal("held while it was being deleted")
	case <-time.After(50 * time.Millisecond):
	}
	n.mu.Lock()
	delete(n.wsClosing, "ws_1")
	n.mu.Unlock()
	close(gone)
	select {
	case release := <-held:
		release()
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting")
	}
}

// The last output of a command goes over the network. When that takes until after the time limit, the command has still
// ended in time.
func TestSlowOutputIsNoTimeout(t *testing.T) {
	n := workNode(t)
	n.mail.welcomed(true)
	run := func(id, script string, stuck bool) JobResult {
		t.Helper()
		n.mail.mu.Lock()
		n.mail.items = nil
		n.mail.mu.Unlock()
		spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", script}, Stream: true})
		done := make(chan struct{})
		if stuck {
			n.connMu.Lock() // a send that hangs
		}
		go func() {
			defer close(done)
			n.runJob(JobDispatch{JobID: id, Kind: "exec", TimeoutS: 3, Spec: spec})
		}()
		if stuck {
			time.Sleep(3500 * time.Millisecond)
			n.connMu.Unlock()
		}
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("the job did not end")
		}
		return sentResult(t, n)
	}
	if r := run("quick", "echo done", true); r.Status != "succeeded" {
		t.Errorf("a command that ended in time: %s", r.Status)
	}
	if r := run("slow", "echo a; sleep 20", false); r.Status != "timed_out" {
		t.Errorf("a command over its limit: %s", r.Status)
	}
}

// "Pause now" stops the jobs that run when it is pressed. The pause is reported over the network first, and a job that
// begins after a quick Resume must not be stopped with them.
func TestPauseNowSparesLaterJobs(t *testing.T) {
	n := workNode(t)
	var old, later bool
	n.jobs["old"] = func() { old = true }
	n.connMu.Lock() // the reports hang
	done := make(chan struct{})
	go func() { defer close(done); n.pauseNow() }()
	waitFor(t, n.isPaused)
	n.mu.Lock()
	n.jobs["later"] = context.CancelFunc(func() { later = true })
	n.mu.Unlock()
	n.connMu.Unlock()
	<-done
	if !old || later {
		t.Errorf("stopped the running job: %v, the later one: %v", old, later)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.pause.stopped["old"] || n.pause.stopped["later"] {
		t.Errorf("noted as stopped by the pause: %v", n.pause.stopped)
	}
}
