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

// Add to library while the file is still being copied in by hand: half a file in the manifest makes the whole one look
// damaged at its first load, and a damaged model is deleted.
func TestAdoptLeavesAFileThatStillGrows(t *testing.T) {
	n := testNode(t)
	dir := filepath.Join(n.modelsDir(), "big")
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "big.gguf")
	os.WriteFile(p, ggufBytes(500, 'b'), 0o644)
	if err := os.Truncate(p, 64<<20); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { // the copy goes on
		defer close(done)
		f, _ := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
		defer f.Close()
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				f.Write([]byte("more"))
			}
		}
	}()
	n.adoptModel("big")
	close(stop)
	<-done
	if n.verifyModel("big"); !exists(p) {
		t.Fatal("the model that was copied in is deleted")
	}
	if m, err := n.modelManifest("big"); err == nil {
		t.Errorf("taken in at %d bytes, half way through", m.Files[0].Bytes)
	}
	n.adoptModel("big") // the copy is complete
	if _, err := n.modelManifest("big"); err != nil {
		t.Errorf("the complete file is not taken in: %v", err)
	}
	if err := n.verifyModel("big"); err != nil || !exists(p) {
		t.Errorf("the complete file: %v", err)
	}
}

// Taking in a big model on a node outlasts a short cut, as copies and loads do. The node goes on and writes the model's
// manifest: with the wait given up, the model was neither in the library nor found on a disk any more.
func TestAdoptOutlastsACut(t *testing.T) {
	c := chatController(t)
	clearOps(c)
	conn := func(nc *nodeConn) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.liveLocked("n").conn, c.liveLocked("n").mail = nc, &mailBox{run: "r"}
		c.nodes["n"].Hello = &Hello{Ops: []string{opKey("model.adopt", "m")}}
		c.opWake.fire()
	}
	conn(&nodeConn{})
	c.mu.Lock()
	c.liveLocked("n").adopts = map[string]bool{"m": true} // asked for
	c.mu.Unlock()
	c.setNodeOp("n", OpStatus{Op: "model.adopt", Target: "m", State: "checking"})
	done := make(chan struct{})
	go func() { defer close(done); c.finishNodeAdopt(foundModel{Node: "n", Name: "m"}) }()
	time.Sleep(100 * time.Millisecond) // the wait has begun
	conn(nil)
	select {
	case <-done:
		t.Fatal("given up at once when the connection dropped")
	case <-time.After(1500 * time.Millisecond):
	}
	conn(&nodeConn{})
	c.mu.Lock()
	c.nodes["n"].Hello.Models = []ModelInfo{{Name: "m", Bytes: 5, Files: []ModelFile{{Path: "m.gguf", Bytes: 5}}}}
	c.mu.Unlock()
	c.handleNodeMessage("n", &Envelope{Type: "node.op_status", Body: []byte(`{"op":"model.adopt","target":"m","state":"done"}`)})
	waitChan(t, done, "the end of the wait")
	if c.models["m"] == nil {
		t.Error("the model is not in the library")
	}
}

// Pause does not wait until what an earlier run left has been read through, and that part shows how far it is.
func TestResumedDownloadStopsWhileItReadsWhatIsThere(t *testing.T) {
	for _, name := range []string{"m.gguf", "m.gguf.part"} { // a finished part of a split model, and an unfinished one
		dst := filepath.Join(t.TempDir(), "m.gguf")
		p := filepath.Join(filepath.Dir(dst), name)
		os.WriteFile(p, nil, 0o644)
		if err := os.Truncate(p, 100<<20); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		var at int64
		_, err := downloadResumable(ctx, nil, "", "", dst, 100<<20, func(d int64) {
			if at == 0 {
				at = d
			}
			cancel() // Pause, at the first sign of life
		})
		if err != context.Canceled || at == 0 || at > 50<<20 {
			t.Errorf("%s: %v, first heard of at %s", name, err, humanBytes(at))
		}
	}
}

// Unload during a copy from another node takes the copy's token back, so it fails on the node. That is no failed model.
func TestGivenUpPeerCopyIsNoFailure(t *testing.T) {
	c := poolTestController(t)
	clearOps(c)
	for _, id := range []string{"a", "s"} {
		c.nodes[id] = peerNode("m")
		c.nodes[id].ID = id
	}
	gotA := recordingNode(t, c, "a")
	recordingNode(t, c, "s")
	m := &ModelRec{Name: "m", Files: []ModelFile{{Path: "a.gguf", Bytes: 5, SHA256: strings.Repeat("ab", 32)}}}
	fails := func() (n int, shown bool) {
		c.mu.Lock()
		c.recordNodeOpLocked("a", OpStatus{Op: "model.push", Target: "m", State: "failed", Error: "download a.gguf: s returned 401 Unauthorized"})
		op := c.peekLiveLocked("a").op
		c.mu.Unlock()
		if op == nil {
			return 0, false
		}
		return op.LastFailure.Count, op.State == "failed"
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.copyFromPeers(ctx, "a", m) }()
	waitFor(t, func() bool { return slices.Contains(gotA(), "model.push") })
	cancel() // Unload
	<-done
	if n, shown := fails(); n != 0 || shown {
		t.Errorf("the copy that was given up counts as %d failures, shown: %v", n, shown)
	}
	c.setNodeOp("a", OpStatus{Op: "model.push", Target: "m", State: "downloading"}) // asked for again
	if n, shown := fails(); n != 1 || !shown {
		t.Errorf("a later copy that fails: %d, shown: %v", n, shown)
	}
}

// A loose file with the name of a model folder that the controller does not know (from another cluster): "done" would put
// the folder's model in the library in its place.
func TestAdoptIsNotDoneForAnotherModel(t *testing.T) {
	n, got := listeningNode(t)
	dir := filepath.Join(n.modelsDir(), "solo")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"name":"solo","files":[{"path":"old.gguf","bytes":5}]}`), 0o644)
	os.WriteFile(filepath.Join(n.modelsDir(), "solo.gguf"), ggufBytes(500, 'b'), 0o644)
	n.adoptModel("solo")
	_ = n.send("end", nil)
	for env := range got {
		if env.Type == "end" {
			break
		}
		if strings.Contains(string(env.Body), `"done"`) {
			t.Fatalf("said to be done: %s", env.Body)
		}
	}
	if !exists(filepath.Join(n.modelsDir(), "solo.gguf")) {
		t.Error("the loose file is gone")
	}
}
