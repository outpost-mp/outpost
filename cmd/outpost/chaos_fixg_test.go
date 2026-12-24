package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// D3-2: the same wait when the chat needs something of the node's model (an image needs a Vision model,
// "model:<name>" needs that model). The node's heartbeat shows no model while it loads back, so the test
// on the node goes by the model its saved load settings name.
func TestChatWaitsForRestartingNodeWithImageOrModelChoice(t *testing.T) {
	for _, tc := range []struct{ name, pref string }{{"image", "auto"}, {"model choice", chatModelPref + "m"}} {
		t.Run(tc.name, func(t *testing.T) {
			c := chatController(t)
			clearRestartsAndUpdates(c)
			c.nodeGone = [2]time.Duration{300 * time.Millisecond, 50 * time.Millisecond}
			c.models["m"] = &ModelRec{HFFiles: []string{"m-Q4_K_M.gguf", "mmproj-F16.gguf"}}
			silentNode(t, c, "n")
			c.chats["c1"] = &Chat{ID: "c1"}
			msgs := []ChatMsg{{Role: "user", Text: "hello"}}
			var load func(string) string
			if tc.pref == "auto" {
				msgs[0].Images = []string{"a.png"}
				load = func(string) string { return "data:image/png;base64,AAAA" }
			}
			hist := chatHistoryDocs(msgs, load, nil)
			done := make(chan ChatMsg, 1)
			go func() { done <- c.answerChatRun(context.Background(), "c1", tc.pref, hist, false, nil, func() {}) }()
			time.Sleep(200 * time.Millisecond)
			c.mu.Lock()
			c.liveLocked("n").restarts = time.Now()
			c.liveLocked("n").hb = &Heartbeat{}
			c.peekLiveLocked("n").conn = nil
			c.mu.Unlock()
			time.Sleep(time.Second) // past the grace: the answer is cut off and waits
			select {
			case msg := <-done:
				t.Fatalf("gave up instead of waiting: %+v", msg)
			default:
			}
			var specs []InferenceSpec
			var mu sync.Mutex
			fakeInferNode(t, c, "n", &specs, &mu)
			c.mu.Lock()
			c.peekLiveLocked("n").restarts = time.Time{}
			c.liveLocked("n").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true}
			c.mu.Unlock()
			select {
			case msg := <-done:
				if msg.Error != "" || msg.Text != "echo: hello" {
					t.Fatalf("answer %+v", msg)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("no answer after the node came back")
			}
			// A node that is coming back with another model, or one that cannot read images, is still not waited for.
			c.mu.Lock()
			c.liveLocked("n").restarts = time.Now()
			c.liveLocked("n").hb = &Heartbeat{}
			c.peekLiveLocked("n").conn = nil
			c.nodes["n"].LoadPrefs.Name = "other"
			c.mu.Unlock()
			if c.chatNodeVision("n") || c.chatNodeModel("n") != "other" {
				t.Fatalf("model coming back: %q, vision %v", c.chatNodeModel("n"), c.chatNodeVision("n"))
			}
		})
	}
}

// CH-4: a node drops out after the answer already did something the person allowed (started a task, ran a
// command on a server). A second try would do it again, so the chat stops with a plain line instead of
// answering again on another node. Without an action the other node still takes over.
func TestChatNotAnsweredAgainAfterAnAction(t *testing.T) {
	for _, did := range []bool{false, true} {
		c := chatController(t)
		c.nodeGone = [2]time.Duration{300 * time.Millisecond, 50 * time.Millisecond}
		silentNode(t, c, "n")
		c.nodes["n2"] = &NodeRec{ID: "n2", Name: "other-box", LoadPrefs: &ModelLoad{Name: "m", Ctx: 4096}}
		c.liveLocked("n2").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true}
		var specs []InferenceSpec
		var mu sync.Mutex
		fakeInferNode(t, c, "n2", &specs, &mu)
		c.chats["c1"] = &Chat{ID: "c1"}
		acted := &actedFlag{}
		ctx := context.WithValue(context.Background(), actedKey{}, acted)
		if did {
			markActed(ctx) // as a tool's card answered yes does while the first node is still answering
		}
		go func() {
			time.Sleep(200 * time.Millisecond)
			c.mu.Lock()
			c.peekLiveLocked("n").conn = nil
			c.mu.Unlock()
		}()
		msg := c.answerChatNode(ctx, "c1", "n", chatHistoryDocs([]ChatMsg{{Role: "user", Text: "hello"}}, nil, nil), false, nil, func() {})
		mu.Lock()
		calls := len(specs)
		mu.Unlock()
		if !did {
			if msg.Error != "" || msg.Text != "echo: hello" || calls != 1 {
				t.Fatalf("no action: the other node should answer: %+v (%d calls)", msg, calls)
			}
			continue
		}
		if calls != 0 || msg.Text != "" || !strings.Contains(msg.Error, "went offline while answering") || !strings.HasSuffix(msg.Error, notAnsweredAgain) {
			t.Fatalf("after an action: answered again (%d calls): %+v", calls, msg)
		}
	}
}

// CH-4: what counts as an action. A look at the cluster does not; a change that goes ahead does, with a
// card or through Always allow; a change the person refused does not.
func TestMarkActedOnlyWhenAnActionGoesAhead(t *testing.T) {
	c, a, _ := clusterFixture(t)
	ct := c.newClusterTools(a.ID, true, "")
	args := map[string]any{"node": "gpu-box"}
	fresh := func() (context.Context, *actedFlag) {
		f := &actedFlag{}
		return context.WithValue(context.Background(), actedKey{}, f), f
	}
	ctx, f := fresh()
	if _, ok := ct.exec(ctx, "cluster_status", nil); !ok || f.get() {
		t.Fatalf("a look at the cluster counted as an action (ok %v)", ok)
	}
	card := answerCard(t, c, a, "no")
	if out, _ := ct.exec(ctx, actUnload, args); out != actionDeclined || f.get() {
		t.Fatalf("a refused action counted: %q %v", out, f.get())
	}
	<-card
	card = answerCard(t, c, a, "yes")
	if _, ok := ct.exec(ctx, actUnload, args); !ok || !f.get() {
		t.Fatalf("an allowed action did not count (ok %v)", ok)
	}
	<-card
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: "m"}
	c.setAlwaysAllow(adminID, actUnload, true)
	ctx, f = fresh()
	if _, ok := ct.exec(ctx, actUnload, args); !ok || !f.get() {
		t.Fatalf("an action through Always allow did not count (ok %v)", ok)
	}
	markActed(context.Background()) // outside an answer: nothing to mark, no panic
}
