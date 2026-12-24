package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TK-4: Stop while the tests wait for the automatic tool install leaves the
// task cancelled; it does not go on to finish as "done" with a result message.
func TestStopDuringToolInstallStaysCancelled(t *testing.T) {
	c := chatController(t)
	c.nodes = map[string]*NodeRec{"a": {ID: "a", ExecEnabled: true, Hello: &Hello{Shell: "sh", OS: "plan9", Arch: "none"}}}
	setConns(c, map[string]*nodeConn{"a": {}})
	setHB(c, map[string]*Heartbeat{"a": {}})
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(repo, 0o755)
	os.WriteFile(filepath.Join(repo, "test_app.py"), []byte("def test_a():\n    assert True\n"), 0o644)
	tk := &Task{ID: "t1", dir: dir, repo: repo, Status: "running", Plan: &Plan{TestCommand: "uv run pytest"}}
	if got := c.execNodesFor(tk); len(got) != 1 {
		t.Fatalf("the rig needs one exec node, got %v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	autoToolMu.Lock() // the install step waits here, as it would for a download
	done := make(chan struct{})
	go func() { defer close(done); c.testAndFix(ctx, tk) }()
	time.Sleep(50 * time.Millisecond)
	cancel() // what Stop does
	tk.setStatus("cancelled")
	autoToolMu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("testAndFix did not return")
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.Status != "cancelled" {
		t.Fatalf("status %q after Stop, want cancelled", tk.Status)
	}
	for _, m := range tk.Messages {
		if m.Kind == "result" {
			t.Fatal("a stopped task got a result message")
		}
	}
}
