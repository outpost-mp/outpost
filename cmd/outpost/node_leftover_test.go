package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Faults that reviews of the node had written down and left (docs/roadmap, "Found and left").

// A small model server that dies while nobody asks for it is not counted as running, and starts again when needed.
func TestSmallServerThatDiesIsForgotten(t *testing.T) {
	s := newStartNode(t)
	s.model("small", "small.gguf")
	s.embed = newEmbedMgr(s.Node)
	t.Cleanup(s.embed.stop)
	if _, ei := s.embed.ensure(context.Background(), "small"); ei != nil {
		t.Fatal(ei.Message)
	}
	if m := s.embed.modelName(); m != "small" {
		t.Fatalf("running with %q", m)
	}
	s.embed.mu.Lock()
	proc := s.embed.cmd.Process
	s.embed.mu.Unlock()
	proc.Kill()
	waitFor(t, func() bool { return s.embed.modelName() == "" })
	if _, ei := s.embed.ensure(context.Background(), "small"); ei != nil || s.embed.modelName() != "small" {
		t.Errorf("it did not start again: %v", ei)
	}
}

// A picture server that never answers is stopped when its time is up.
func TestPictureServerThatNeverAnswersIsStopped(t *testing.T) {
	old := sdReadyLimit
	sdReadyLimit = 1500 * time.Millisecond
	t.Cleanup(func() { sdReadyLimit = old })
	n := sdTestNode(t, "b1")
	dir := filepath.Join(n.sdDir(), "b1-linux-x64-cpu")
	os.Remove(filepath.Join(dir, "sd-server"))
	pidFile := filepath.Join(dir, "pid")
	writeAt(t, filepath.Join(dir, "sd-server"), "#!/bin/sh\ncase \"$*\" in *--listen-port*) ;; *) exit 0;; esac\necho $$ > '"+pidFile+"'\nexec sleep 60\n")
	if err := os.Chmod(filepath.Join(dir, "sd-server"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, _ := runGenJob(t, n, fluxSpec())
	if res.Status != "failed" || res.Error == nil || !strings.Contains(res.Error.Message, "timed out waiting") {
		t.Fatalf("%+v %v", res, res.Error)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatal("the picture server was never started")
	}
	if n.sd.running() {
		t.Error("the picture server is left running")
	}
}

// Reports about operations have a limit too, for a node that is away for long: the oldest go, after what jobs left.
func TestOperationReportsHaveALimit(t *testing.T) {
	old := mailMax
	mailMax = 100
	t.Cleanup(func() { mailMax = old })
	n := &Node{}
	n.mail.add(mailItem{seq: 1, typ: "job.result", job: "a", b: make([]byte, 30)})
	for seq := int64(2); seq <= 20; seq++ {
		n.mail.add(mailItem{seq: seq, typ: "node.op_status", b: make([]byte, 20)})
	}
	var left []int64
	for _, it := range n.mail.items {
		left = append(left, it.seq)
	}
	if !slices.Equal(left, []int64{16, 17, 18, 19, 20}) || n.mail.bytes != 100 {
		t.Errorf("left %v, %d bytes", left, n.mail.bytes)
	}
}
