package main

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Many nodes connecting at once must cost one save of the node list, not one per node (perf_nodes_test.go found that
// 200 reconnecting nodes held the main lock for over half a second), and a booked save must not be lost on shutdown.
func TestSaveNodesSoonCoalescesAndFlushes(t *testing.T) {
	asyncStateWrites = true
	oldDelay := nodesSaveDelay
	nodesSaveDelay = time.Hour // only flushState writes it in this test
	defer func() { asyncStateWrites, nodesSaveDelay = false, oldDelay }()
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	c.mu.Lock()
	for i := 0; i < 50; i++ {
		id := "nd_" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		c.nodes[id] = &NodeRec{ID: id, Name: id}
		c.saveNodesSoonLocked()
	}
	due := c.nodesDue
	c.mu.Unlock()
	if !due {
		t.Fatal("no save booked")
	}
	c.files.flush()
	if _, err := os.Stat(c.nodesPath()); err == nil {
		t.Fatal("the node list was saved at once, not booked")
	}
	c.flushState()
	b, err := os.ReadFile(c.nodesPath())
	if err != nil {
		t.Fatal(err)
	}
	var list []NodeRec
	if json.Unmarshal(b, &list) != nil || len(list) != 50 {
		t.Fatalf("saved %d nodes, want 50", len(list))
	}
	if c.nodesDue {
		t.Fatal("the booking is still open after the save")
	}

	// The timer writes it too, and a direct save in between ends the booking.
	nodesSaveDelay = 20 * time.Millisecond
	c.mu.Lock()
	c.nodes["nd_late"] = &NodeRec{ID: "nd_late"}
	c.saveNodesSoonLocked()
	c.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c.files.flush()
		b, _ := os.ReadFile(c.nodesPath())
		var list []NodeRec
		if json.Unmarshal(b, &list) == nil && len(list) == 51 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the booked save never ran")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestNodeEventsSaveIsBookedAndFlushed(t *testing.T) {
	asyncStateWrites = true
	oldDelay := nodeEventsSaveDelay
	nodeEventsSaveDelay = time.Hour
	defer func() { asyncStateWrites, nodeEventsSaveDelay = false, oldDelay }()
	c := &Controller{dataDir: t.TempDir()}
	for i := 0; i < 100; i++ {
		c.recordNodeEvent("nd_a", "connected", "Connected", "")
	}
	c.files.flush()
	path := filepath.Join(c.dataDir, "node_events.json")
	if _, err := os.Stat(path); err == nil {
		t.Fatal("the history was saved at once, not booked")
	}
	c.flushState()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var ev map[string][]nodeEvent
	if json.Unmarshal(b, &ev) != nil || len(ev["nd_a"]) != 100 {
		t.Fatalf("saved %d events, want 100", len(ev["nd_a"]))
	}
}

func TestWriteJSONGzip(t *testing.T) {
	v := map[string]any{"nodes": []string{"a", "b"}}
	r := httptest.NewRequest("GET", "/api/state", nil)
	w := httptest.NewRecorder()
	writeJSONGzip(w, r, 200, v)
	if w.Header().Get("Content-Encoding") != "" || w.Body.String() != "{\"nodes\":[\"a\",\"b\"]}\n" {
		t.Fatalf("plain answer for a client without gzip: %q %q", w.Header().Get("Content-Encoding"), w.Body.String())
	}
	r.Header.Set("Accept-Encoding", "gzip, deflate, br")
	w = httptest.NewRecorder()
	writeJSONGzip(w, r, 200, v)
	if w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", w.Header())
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(zr)
	if string(b) != "{\"nodes\":[\"a\",\"b\"]}\n" {
		t.Fatalf("body %q", b)
	}
}
