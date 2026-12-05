package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const startTaskText = "On it.\\n[start task]\\nadd a readme\\n[/start task]"

func holdOfStartedTask(t *testing.T, c *Controller, msg ProjectChatMsg) string {
	t.Helper()
	if len(msg.Tasks) != 1 {
		t.Fatalf("expected one started task: %+v", msg)
	}
	c.mu.Lock()
	tk := c.tasks[msg.Tasks[0]]
	c.mu.Unlock()
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if !tk.FromChat {
		t.Fatal("not started from the chat")
	}
	return tk.HoldReason
}

// An answer that read a web page and then asked for a task: the task is created, but its plan waits.
func TestWebAnswerHoldsStartedTaskPlan(t *testing.T) {
	c, p, pc, _ := projectWebRig(t, true,
		`{"content":[{"type":"tool_use","id":"t1","name":"web_search","input":{"query":"hermes ai"}}],"usage":{"input_tokens":10,"output_tokens":5}}`,
		fmt.Sprintf(claudeText, startTaskText))
	msg := c.answerProjectChat(context.Background(), p, pc)
	if hold := holdOfStartedTask(t, c, msg); hold != taintedHold {
		t.Fatalf("after a web look-up the plan must wait; hold = %q", hold)
	}
	if got := autoApproveHold(&Task{Planner: "node:n1", HoldReason: taintedHold}, &Plan{}); got != taintedHold {
		t.Fatalf("autoApproveHold = %q", got)
	}
}

// Without any web look-up the task starts on its own as before.
func TestAnswerWithoutWebReadDoesNotHold(t *testing.T) {
	c, p, pc, _ := projectWebRig(t, true, fmt.Sprintf(claudeText, startTaskText))
	msg := c.answerProjectChat(context.Background(), p, pc)
	if hold := holdOfStartedTask(t, c, msg); hold != "" {
		t.Fatalf("no web read, no hold; got %q", hold)
	}
}

// A document from a link in the conversation counts as outside text.
func TestWebDocumentTaintsChat(t *testing.T) {
	ch := &Chat{ID: "c1", Messages: []ChatMsg{{Role: "user", Docs: []DocInfo{{Name: "a.txt"}}}}}
	if chatHasWebDocs(ch) {
		t.Fatal("a typed-in document is not outside text")
	}
	ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Docs: []DocInfo{{Name: "page.txt", Web: true}}})
	if !chatHasWebDocs(ch) {
		t.Fatal("a document from a link is outside text")
	}
	if chatHasWebDocs(nil) {
		t.Fatal("nil chat")
	}
}

// Always allow does not skip the card once the answer used outside text.
func TestAlwaysAllowIgnoredWhenTainted(t *testing.T) {
	c, a, _ := clusterFixture(t)
	ct := c.newClusterTools(a.ID, true, "")
	c.setAlwaysAllow(adminID, actUnload, true)
	args := map[string]any{"node": "gpu-box"}
	ctx := context.Background()
	if out, ok := ct.exec(ctx, actUnload, args); !ok || !strings.HasPrefix(out, "Unloaded") {
		t.Fatalf("Always allow should skip the card: %q %v", out, ok)
	}
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: "m"}
	st := &webStats{}
	st.onTaint = ct.setTainted
	st.taint()
	card := answerCard(t, c, a, "no")
	if out, ok := ct.exec(ctx, actUnload, args); ok || out != actionDeclined {
		t.Fatalf("tainted answer must ask: %q %v", out, ok)
	}
	if got := <-card; got == "no card" {
		t.Fatal("no card was shown")
	}
}
