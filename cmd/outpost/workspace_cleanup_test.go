package main

import (
	"context"
	"encoding/json"
	"os"
	"runtime"
	"testing"
	"time"
)

// A job that leaves a big collected file keeps its workspace only when it ran
// to the end (the controller fetches the file, then closes it). A cancelled
// or timed-out job's workspace is deleted at once, since nobody fetches it.
func TestWorkspaceKeptOnlyForFetchableJobs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	t.Setenv("OUTPOST_PEER_PORT", "0")
	n := newTestPeerNode(t)
	n.jobs, n.wsLastUsed = map[string]context.CancelFunc{}, map[string]time.Time{}
	n.execEnabled, n.sandbox = true, sandboxOff
	n.startPeerServer()
	if n.peerInfo() == nil {
		t.Fatal("peer server did not start")
	}
	run := func(id, script string, timeoutS int) {
		spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", script}})
		n.runJob(JobDispatch{JobID: id, Kind: "exec", TimeoutS: timeoutS, Collect: []string{"big.bin"}, Spec: spec})
	}
	const write = "head -c 1200000 /dev/zero > big.bin"

	run("jobok", write, 30)
	if _, err := os.Stat(n.wsDir("ws_jobok")); err != nil {
		t.Fatalf("a finished job's workspace should wait for the controller's fetch: %v", err)
	}
	if _, ok := n.wsLastUsed["ws_jobok"]; !ok {
		t.Error("a kept workspace must be on the janitor's list")
	}

	run("jobslow", write+"; sleep 10", 1)
	if _, err := os.Stat(n.wsDir("ws_jobslow")); !os.IsNotExist(err) {
		t.Fatalf("a timed-out job's workspace was left on the node (err %v)", err)
	}
	if _, ok := n.resolvePeerFile("art/jobslow/big.bin"); ok {
		t.Error("a timed-out job's file is still served")
	}
}

// SB-2: the janitor deletes workspaces left unused for workspaceTTL, but never the one a
// command is still running in, and the time for the controller's fetch counts from its end.
func TestJanitorLeavesARunningJobsWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	t.Setenv("OUTPOST_PEER_PORT", "0")
	n := newTestPeerNode(t)
	n.jobs, n.wsLastUsed = map[string]context.CancelFunc{}, map[string]time.Time{}
	n.execEnabled, n.sandbox = true, sandboxOff
	n.startPeerServer()

	// The command waits for a file, so the test decides when it ends.
	spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", "head -c 1200000 /dev/zero > big.bin; while [ ! -e go ]; do sleep 0.05; done"}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.runJob(JobDispatch{JobID: "joblong", Kind: "exec", TimeoutS: 60, Collect: []string{"big.bin"}, Spec: spec})
	}()
	dir := n.wsDir("ws_joblong")
	waitFor(t, func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		_, ok := n.wsLastUsed["ws_joblong"]
		return ok
	})
	long := time.Now().Add(workspaceTTL + time.Hour) // the command has been running for longer than the limit
	for _, id := range n.idleWorkspaces(long) {
		n.closeWorkspace(id, "ttl") // what the janitor does each minute
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("the workspace of a command that is still running was deleted: %v", err)
	}
	if err := os.WriteFile(dir+"/go", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the job did not end")
	}
	// It ended with a big file for the controller to fetch: kept, and idle only workspaceTTL after the end.
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("a finished job's workspace should wait for the controller's fetch: %v", err)
	}
	if got := n.idleWorkspaces(time.Now().Add(workspaceTTL - time.Minute)); len(got) != 0 {
		t.Fatalf("idle before the time is up: %v", got)
	}
	if got := n.idleWorkspaces(time.Now().Add(workspaceTTL + time.Minute)); len(got) != 1 || got[0] != "ws_joblong" {
		t.Fatalf("a workspace nobody fetched from must still be cleaned up, got %v", got)
	}
}
