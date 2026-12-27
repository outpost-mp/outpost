package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// "Add to library" for a model found on a node takes the node minutes (it reads the whole file), and the button stays
// there. Only the first request's wait put the model in the library: after a lost connection the node finished its work,
// the model was no longer "found", and it was in no list at all.
func TestFoundModelIsAddedAfterALostConnection(t *testing.T) {
	g := newNodeLink(t)
	h := helloNow()
	h.StrayModels = []StrayModel{{Name: "solo", Bytes: 5, Files: []ModelFile{{Path: "solo.gguf", Bytes: 5}}}}
	l := g.connect("k1", h)
	w := httptest.NewRecorder()
	g.c.handleAdoptModel(w, httptest.NewRequest("POST", "/api/models/adopt", strings.NewReader(`{"where":"node","node":"n1","name":"solo"}`)))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	l.CloseNow()
	g.eventually("the wait for the node ends", func(c *Controller) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		op := c.peekLiveLocked("n1").op
		return op != nil && op.State == "failed"
	})
	h.StrayModels, h.Models = nil, []ModelInfo{{Name: "solo", Bytes: 5, Files: []ModelFile{{Path: "solo.gguf", Bytes: 5}}}}
	l = g.connect("k1", h)
	l.say("node.op_status", OpStatus{Op: "model.adopt", Target: "solo", State: "done"})
	g.eventually("the model is in the library", func(c *Controller) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.models["solo"] != nil
	})
}

// A node does not get to put models in the library that nobody asked it to take in.
func TestNodeCannotAddAModelUnasked(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Models: []ModelInfo{{Name: "odd", Bytes: 5, Files: []ModelFile{{Path: "a.gguf", Bytes: 5}}}}}
	c.handleNodeMessage("n", &Envelope{Type: "node.op_status", Body: []byte(`{"op":"model.adopt","target":"odd","state":"done"}`)})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models["odd"] != nil {
		t.Error("the model was added")
	}
}

// Pressed twice: the second request said that the model is not there, over the first one's success.
func TestFoundModelAskedForTwice(t *testing.T) {
	n, got := listeningNode(t)
	if err := os.MkdirAll(n.modelsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.modelsDir(), "solo.gguf"), ggufBytes(200, 's'), 0o644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { n.adoptModel("solo") })
	}
	wg.Wait()
	n.adoptModel("solo")
	_ = n.send("end", nil)
	done := 0
	for env := range got {
		if env.Type == "end" {
			break
		}
		if s := string(env.Body); strings.Contains(s, `"failed"`) {
			t.Error(s)
		} else if strings.Contains(s, `"done"`) {
			done++
		}
	}
	if done != 3 {
		t.Errorf("%d of 3 requests were reported done", done)
	}
}
