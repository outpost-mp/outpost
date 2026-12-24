package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// answerCardAfter waits for the chat's action card, runs change (what happened on the cluster while the
// card waited), then answers yes through the route.
func answerCardAfter(c *Controller, ch *Chat, change func()) <-chan bool {
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/prompt", c.handleChatPrompt)
	done := make(chan bool, 1)
	go func() {
		for i := 0; i < 300; i++ {
			ch.mu.Lock()
			p := ch.Prompt
			ch.mu.Unlock()
			if p != nil && p.State == "action" {
				change()
				body, _ := json.Marshal(map[string]string{"action": "yes", "id": p.ID})
				m.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/chats/"+ch.ID+"/prompt", strings.NewReader(string(body))))
				done <- true
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		done <- false
	}()
	return done
}

// TS-2: the card can wait two minutes. A node that became busy, or whose model changed, while it waited is
// left alone after the yes.
func TestUnloadChecksTheNodeAgainAfterTheCard(t *testing.T) {
	c, a, _ := clusterFixture(t)
	ct := c.newClusterTools(a.ID, true, "")
	ctx := context.Background()
	args := map[string]any{"node": "gpu-box"}
	loaded := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.nodes["n"].LoadPrefs != nil
	}

	card := answerCardAfter(c, a, func() { c.mu.Lock(); c.liveLocked("n").reserved = 1; c.mu.Unlock() })
	out, ok := ct.exec(ctx, actUnload, args)
	if !<-card {
		t.Fatal("no card")
	}
	if ok || !strings.Contains(out, "working") || !loaded() {
		t.Fatalf("unloaded under a job that started while the card waited: %q %v loaded=%v", out, ok, loaded())
	}

	c.mu.Lock()
	c.liveLocked("n").reserved = 0
	c.mu.Unlock()
	card = answerCardAfter(c, a, func() { c.mu.Lock(); c.peekLiveLocked("n").hb.LoadedModel = "other"; c.mu.Unlock() })
	out, ok = ct.exec(ctx, actUnload, args)
	if !<-card {
		t.Fatal("no card")
	}
	if ok || !strings.Contains(out, "changed while waiting") || !loaded() {
		t.Fatalf("unloaded a model the card did not name: %q %v loaded=%v", out, ok, loaded())
	}
}

func TestLoadChecksTheNodeAgainAfterTheCard(t *testing.T) {
	const id = "qwen2.5-coder-7b-q4km" // from the catalog: a download that replaces m, so a card is shown
	for name, change := range map[string]func(c *Controller){
		"working":               func(c *Controller) { c.liveLocked("n").reserved = 1 },
		"changed while waiting": func(c *Controller) { c.peekLiveLocked("n").hb.LoadedModel = "other" },
	} {
		c, a, _ := clusterFixture(t)
		c.nodes["n"].Hello = bigCPU()
		c.catShapes = fakeCatalogShapes()
		ct := c.newClusterTools(a.ID, true, "")
		card := answerCardAfter(c, a, func() { c.mu.Lock(); change(c); c.mu.Unlock() })
		out, ok := ct.exec(context.Background(), actLoadModel, map[string]any{"model": id, "node": "gpu-box"})
		if !<-card {
			t.Fatalf("%s: no card: %q", name, out)
		}
		time.Sleep(100 * time.Millisecond) // a load that went ahead adds the model in the background
		c.mu.Lock()
		_, added := c.models[id]
		c.mu.Unlock()
		if ok || !strings.Contains(out, name) || added {
			t.Fatalf("%s: the load went ahead: %q %v added=%v", name, out, ok, added)
		}
	}
}
