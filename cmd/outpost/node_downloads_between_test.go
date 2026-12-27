package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// downloadResumable keeps a note beside its .part (store.MarkPart). A stopped download of a split model was taken for a
// model somebody copied in: a clean-up left it, and it was offered for the library with its first part only.
func TestStoppedDownloadWithItsNoteIsInterrupted(t *testing.T) {
	part1, part2 := ggufBytes(300, 'a'), ggufBytes(4000, 'b')
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if filepath.Base(r.URL.Path) == "m-00001-of-00002.gguf" {
			w.Write(part1)
			return
		}
		w.Header().Set("Content-Length", "4000")
		w.Write(part2[:1000])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	n := testNode(t)
	file := func(name string, data []byte) ModelFetchFile {
		return ModelFetchFile{ModelFile: ModelFile{Path: name, Bytes: int64(len(data)), SHA256: sumHex(data)}, URL: srv.URL + "/acme/m/resolve/main/" + name}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.fetchModel(ModelFetch{Name: "m", Base: srv.URL, Files: []ModelFetchFile{file("m-00001-of-00002.gguf", part1), file("m-00002-of-00002.gguf", part2)}})
	}()
	dir := filepath.Join(n.modelsDir(), "m")
	waitFor(t, func() bool {
		st, err := os.Stat(filepath.Join(dir, "m-00002-of-00002.gguf.part"))
		return err == nil && st.Size() == 1000
	})
	n.stopFetch("m")
	<-done
	if s := n.listStrays(); len(s) != 0 {
		t.Errorf("half a model is offered for the library: %+v", s)
	}
	n.cleanupModels(ModelCleanup{Incomplete: true})
	if exists(dir) {
		t.Error("the clean-up of unfinished downloads left it")
	}
}

// Stop reaches every request for the model: also one that waits for the download that is running, which would otherwise
// begin where that one was stopped.
func TestStopAlsoStopsTheWaitingDownload(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 4000)
	asked := make(chan struct{}, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		w.Header().Set("Content-Length", "4000")
		w.Write(data[:1000])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	n := testNode(t)
	mf := ModelFetch{Name: "m", Base: srv.URL, Files: []ModelFetchFile{{ModelFile: ModelFile{Path: "a.gguf", Bytes: 4000, SHA256: sumHex(data)}, URL: srv.URL + "/acme/m/resolve/main/a.gguf"}}}
	n.fetchAsked(mf)
	<-asked
	n.fetchAsked(mf)
	waitFor(t, func() bool { // the second one waits its turn
		n.copies.mu.Lock()
		defer n.copies.mu.Unlock()
		turn := n.copies.by["model m"]
		return turn != nil && turn.users == 2
	})
	n.stopFetch("m")
	waitFor(t, func() bool { return len(n.opsUnderWay()) == 0 || len(asked) > 0 })
	if len(asked) > 0 {
		t.Error("the waiting request went on with the download that was stopped")
		n.stopFetch("m")
	}
	waitFor(t, func() bool { return len(n.opsUnderWay()) == 0 })
	n.fetchMu.Lock()
	defer n.fetchMu.Unlock()
	if len(n.fetchStops) != 0 {
		t.Errorf("%d stopped downloads are still noted", len(n.fetchStops))
	}
}

// A chat does not wait for a long request that runs on a slot of llama-server's own choice while other slots are free. It
// gets one of those for its own, and so do the calls after it: a task whose calls overlap must not keep it away for good.
func TestChatDoesNotWaitBesideFreeSlots(t *testing.T) {
	defer func(d time.Duration) { kvLooseWait = d }(kvLooseWait)
	kvLooseWait = 200 * time.Millisecond
	n, f := kvNode(t, 3)
	f.mu.Lock()
	f.busy = map[int]bool{0: true}
	f.mu.Unlock()
	task, slot := n.llama.kvAcquire(context.Background(), nil)
	if slot != -1 {
		t.Fatalf("slot %d", slot)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, chat := n.llama.kvAcquire(ctx, kvRef(1))
	if ctx.Err() != nil {
		t.Fatal("the chat waited for the other request with a slot free")
	}
	if st == nil || chat < 1 {
		t.Fatalf("state %v, slot %d: want one of its own that is free", st, chat)
	}
	_, next := n.llama.kvAcquire(ctx, nil)
	if next < 1 || next == chat || ctx.Err() != nil {
		t.Fatalf("the task's next call: slot %d, %v", next, ctx.Err())
	}
	n.llama.kvRelease(st, chat, nil, promptProgress{})
	began := time.Now()
	if _, s := n.llama.kvAcquire(ctx, kvRef(1)); s != chat || time.Since(began) > kvLooseWait {
		t.Errorf("the chat's next message: slot %d after %s, want slot %d at once", s, time.Since(began), chat)
	}
	n.llama.kvRelease(task, -1, nil, promptProgress{})
	if _, s := n.llama.kvAcquire(ctx, kvRef(2)); s != 0 {
		t.Errorf("slot %d, want the one the long call gave back", s)
	}
}

// Add new models takes a file only once it no longer grows.
func TestShareAutoAddWaitsForTheCopy(t *testing.T) {
	c, root, _ := shareController(t)
	c.mu.Lock()
	c.settings.ModelShares[0].AutoAdd = true
	c.mu.Unlock()
	file := filepath.Join(root, "Big-Q4_K_M.gguf") // half there already at the first look after a start
	name := modelNameFromFile(filepath.Base(file))
	rec := func() (status string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if m := c.models[name]; m != nil {
			b, _ := json.Marshal(m)
			t.Logf("%s", b)
			return m.Status
		}
		return "none"
	}
	for _, size := range []int{400, 900} {
		os.WriteFile(file, ggufBytes(size, 'b'), 0o644)
		c.scanAllShares()
		if s := rec(); s != "none" {
			t.Fatalf("added while it was being copied (%d bytes so far): %s", size, s)
		}
	}
	c.scanAllShares()
	waitFor(t, func() bool { return rec() == "ready" })
	c.scanAllShares()
	if s := rec(); s != "ready" {
		t.Errorf("then %s", s)
	}
}

// Several requests on slots of llama-server's choice, of which all but one end soon: their slots are used again, and
// nobody waits for the last one.
func TestSlotsOfEndedCallsAreUsedAgain(t *testing.T) {
	defer func(d time.Duration) { kvLooseWait = d }(kvLooseWait)
	kvLooseWait = 200 * time.Millisecond
	n, f := kvNode(t, 4)
	busy := func(m map[int]bool) { f.mu.Lock(); f.busy = m; f.mu.Unlock() }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, _ := n.llama.kvAcquire(ctx, nil)
	n.llama.kvAcquire(ctx, nil)
	n.llama.kvAcquire(ctx, nil)
	busy(map[int]bool{0: true, 1: true, 2: true})
	if _, s := n.llama.kvAcquire(ctx, kvRef(1)); s != 3 {
		t.Fatalf("the first chat: slot %d, want 3", s)
	}
	n.llama.kvRelease(st, -1, nil, promptProgress{})
	n.llama.kvRelease(st, -1, nil, promptProgress{})
	busy(map[int]bool{2: true, 3: true}) // 3 is the chat's own
	for i := range 2 {
		if _, s := n.llama.kvAcquire(ctx, kvRef(byte(2+i))); s != 0 && s != 1 {
			t.Fatalf("chat %d: slot %d (%v), want one of those that are free again", 2+i, s, ctx.Err())
		}
	}
}
