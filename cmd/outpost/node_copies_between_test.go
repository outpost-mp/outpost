package main

import (
	"os"
	"path/filepath"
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
