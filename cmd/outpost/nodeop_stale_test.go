package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A wait for a node's operation must not take the result of an earlier run of
// the same operation as its own: starting the operation clears the old result.
func TestWaitNodeOpIgnoresEarlierRun(t *testing.T) {
	c := chatController(t)
	c.conns["n"], c.nodeOps = &nodeConn{}, map[string]*nodeOpView{}
	c.setNodeOp("n", OpStatus{Op: "runtime", Target: "linux-x64", State: "done"})
	c.setNodeOp("n", OpStatus{Op: "model.load", Target: "m", State: "ready"}) // another operation since
	if err := c.waitNodeOp(context.Background(), "n", "runtime", "linux-x64", 50*time.Millisecond); err != nil {
		t.Fatalf("the kept result should be readable before a new run starts: %v", err)
	}
	c.setNodeOp("n", OpStatus{Op: "runtime", Target: "linux-x64", State: "downloading"}) // a new run starts
	c.setNodeOp("n", OpStatus{Op: "model.load", Target: "m", State: "ready"})
	if err := c.waitNodeOp(context.Background(), "n", "runtime", "linux-x64", 300*time.Millisecond); err == nil {
		t.Fatal("the new run got the earlier run's result")
	}
}

// Every message that starts an operation the controller then waits for is sent
// after the operation is marked as started (setNodeOp), which is what clears an
// earlier run's result. This reads the source, so a new sender cannot forget it.
func TestWaitedNodeOpsAreMarkedBeforeSending(t *testing.T) {
	sendRe := regexp.MustCompile(`\.send\("(runtime\.install|model\.remove|model\.fetch|model\.push|model\.load|rpc\.start)"`)
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "node") {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(b), "\n")
		for i, l := range lines {
			if !sendRe.MatchString(l) {
				continue
			}
			found++
			from := i - 25
			if from < 0 {
				from = 0
			}
			if !strings.Contains(strings.Join(lines[from:i], "\n"), "setNodeOp(") {
				t.Errorf("%s:%d sends %s without marking the operation as started first (setNodeOp)", name, i+1, sendRe.FindStringSubmatch(l)[1])
			}
		}
	}
	if found < 8 {
		t.Fatalf("found only %d senders; the pattern no longer matches the code", found)
	}
}
