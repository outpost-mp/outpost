package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAutoStepsCount(t *testing.T) {
	msgs := []ChatMsg{{Role: "user", Text: "a"}, {Role: "assistant"}, {Role: "user", Auto: "x"}, {Role: "assistant"}, {Role: "user", Auto: "y"}}
	if n := autoSteps(msgs); n != 2 {
		t.Fatalf("got %d", n)
	}
	if n := autoSteps(append(msgs, ChatMsg{Role: "user", Text: "real"})); n != 0 {
		t.Fatalf("owner message resets: %d", n)
	}
}

func TestResultTextInvestigationHasNoTestNote(t *testing.T) {
	tk := &Task{Status: "done", TestStatus: "skipped", Subtasks: make([]*SubtaskState, 3)}
	if s := resultText(tk); strings.Contains(s, "automated tests") || !strings.HasPrefix(s, "Done.") {
		t.Fatalf("investigation: %q", s)
	}
	tk.Touched = []string{"a.go"}
	if s := resultText(tk); !strings.Contains(s, "no automated tests") {
		t.Fatalf("code task: %q", s)
	}
}

func TestTaskDigestCarriesFindings(t *testing.T) {
	tk := &Task{Status: "done", TestStatus: "skipped", Subtasks: []*SubtaskState{{ID: "s1", Report: "Hermes is the Nous model family."}}}
	d := taskDigest(tk, "task_1", "Hermes research", "done")
	for _, want := range []string{"From Outpost", "Hermes is the Nous model family.", "original request"} {
		if !strings.Contains(d, want) {
			t.Fatalf("missing %q in %s", want, d)
		}
	}
}

func TestContinueProjectAnswersAndCaps(t *testing.T) {
	c, p, _, _ := projectWebRig(t, true, fmt.Sprintf(claudeText, "Next step noted."))
	ch := c.projectConvChat(p, true)
	ch.mu.Lock()
	ch.Messages = append(ch.Messages, ChatMsg{ID: "u1", Role: "user", Text: "build a replacement", At: time.Now()})
	for i := 0; i < maxAutoSteps; i++ {
		ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "assistant", Text: "ok"}, ChatMsg{ID: newID("m"), Role: "user", Auto: "x", Text: "x"})
	}
	n := len(ch.Messages)
	ch.mu.Unlock()
	c.continueProject(ch.ID, "Task finished", "text", false)
	ch.mu.Lock()
	if len(ch.Messages) != n {
		t.Fatalf("a sixth continuation was added")
	}
	ch.Messages = ch.Messages[:2] // owner message + one reply
	ch.mu.Unlock()
	c.continueProject(ch.ID, "Task finished", "[From Outpost] done", false)
	ch.mu.Lock()
	added := ch.Messages[2] // not the last one: the lead may have answered already
	ch.mu.Unlock()
	if added.Role != "user" || added.Auto != "Task finished" {
		t.Fatalf("added %+v", added)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ch.mu.Lock()
		done := ch.Busy == "" && len(ch.Messages) > 3
		ch.mu.Unlock()
		if done {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the lead did not answer the continuation")
}

// A message that never reached its thread is said in the project chat also after its fifth Outpost message in a row,
// without asking the model.
func TestProjectChatSaysWhatWasNotSentAtTheCap(t *testing.T) {
	c, p, _, bodies := projectWebRig(t, true, fmt.Sprintf(claudeText, "Noted."))
	ch := c.projectConvChat(p, true)
	ch.mu.Lock()
	ch.Messages = append(ch.Messages, ChatMsg{ID: "u1", Role: "user", Text: "build it", At: time.Now()})
	for i := 0; i < maxAutoSteps; i++ {
		ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "user", Auto: "x", Text: "x"})
	}
	n := len(ch.Messages)
	ch.mu.Unlock()
	c.tellNotSent(ch.ID, "Docs", "This message was not delivered:\n\nuse tabs", true)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if len(ch.Messages) != n+1 || ch.Busy != "" || len(bodies()) != 0 {
		t.Fatalf("%d messages (had %d), busy %q, %d model calls", len(ch.Messages), n, ch.Busy, len(bodies()))
	}
	if last := ch.Messages[n]; last.Role != "assistant" || !strings.HasSuffix(last.Text, "use tabs") || !last.Outside {
		t.Fatalf("last %+v", last)
	}
}

// A conversation can be busy for longer than the six minutes (120 tries) after which a finished task's report was
// dropped: one research run may take 45.
func TestReportWaitsForABusyConversation(t *testing.T) {
	oldPoll := continuePoll
	continuePoll = time.Millisecond
	defer func() { continuePoll = oldPoll }()
	c, p, _, _ := projectWebRig(t, true, fmt.Sprintf(claudeText, "Noted."))
	ch := c.projectConvChat(p, true)
	ch.mu.Lock()
	ch.Messages = append(ch.Messages, ChatMsg{ID: "u1", Role: "user", Text: "build it", At: time.Now()})
	ch.Busy = "answering"
	ch.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.continueProject(ch.ID, "Task finished", "[From Outpost] done", false)
	}()
	select {
	case <-done:
		t.Fatal("the report was given up while the conversation was busy")
	case <-time.After(time.Second):
	}
	ch.mu.Lock()
	ch.Busy = ""
	ch.mu.Unlock()
	<-done
	waitUntil(t, "the report and its answer", func() bool {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		var texts []string
		for _, m := range ch.Messages {
			texts = append(texts, m.Role+" "+m.Auto)
		}
		return ch.Busy == "" && slices.Contains(texts, "user Task finished") && texts[len(texts)-1] == "assistant "
	})
}
