package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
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
