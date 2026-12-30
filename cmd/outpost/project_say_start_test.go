package main

import (
	"strings"
	"sync/atomic"
	"testing"
)

func TestSaysStartOnly(t *testing.T) {
	for text, want := range map[string]bool{
		"Starting a task to delete old_notes.txt.":                                      true,
		"Starting a task for it.\n[start task]\nDelete old_notes.txt\n[/start task]":    false,
		"Starting a task for it.\n[task]\nDelete old_notes.txt\n[/task]":                false,
		"Starting a research thread on it.\n[start research]\nTides\n[/start research]": false,
		"I can delete it if you like.":                                                  false,
	} {
		if got := saysStartOnly(text); got != want {
			t.Errorf("saysStartOnly(%q) = %v", text, got)
		}
	}
}

// A node's model that says it starts a task and writes no block is asked once more, and the second answer's block
// starts the task. A second answer without one leaves the first, with the line that says nothing was started.
func TestProjectChatAsksAgainWhenNothingStarted(t *testing.T) {
	for name, second := range map[string]string{
		"block":    "Starting a task to delete old_notes.txt.\n[start task]\nDelete old_notes.txt\n[/start task]",
		"no block": "I'm starting a task now.",
	} {
		t.Run(name, func(t *testing.T) {
			g := newChatRig(t)
			c := g.c
			retireTasksAtCleanup(t, c)
			p := testProjectIn(t, c, "proj_a", "Shed")
			p.slot <- struct{}{} // the task waits
			t.Cleanup(func() { waitThreadsIdle(t, c) })
			var again atomic.Int32
			hold := func(spec InferenceSpec) string {
				switch last := spec.Messages[len(spec.Messages)-1].Content; {
				case last == sayStartAgain:
					again.Add(1)
					return second
				case strings.Contains(last, "delete old_notes.txt"):
					return "Starting a task to delete old_notes.txt."
				}
				return "Noted."
			}
			fakeInferHold.Store(&hold)
			noTools := func(InferenceSpec) []WireToolCall { return nil }
			fakeInferTools.Store(&noTools)
			t.Cleanup(func() { fakeInferHold.Store(nil); fakeInferTools.Store(nil) })

			ch := g.start(t, `{"text":"delete old_notes.txt","project_id":"proj_a"}`, "sA")
			ch.mu.Lock()
			m := ch.Messages[1]
			ch.mu.Unlock()
			if n := again.Load(); n != 1 {
				t.Fatalf("asked again %d times", n)
			}
			if name == "block" {
				if len(m.Threads) != 1 || strings.Contains(m.Text, startedNothingNote) || !strings.Contains(m.Note, askedAgainNote) {
					t.Fatalf("%+v", m)
				}
			} else if len(m.Threads) != 0 || !strings.HasPrefix(m.Text, startedNothingNote) || strings.Contains(m.Note, askedAgainNote) {
				t.Fatalf("%+v", m)
			}
		})
	}
}

// The project chat is told when an approved plan was behind what a thread answered.
func TestThreadReportSaysPlanWasApproved(t *testing.T) {
	_, text := threadReportText([]threadReport{{id: "chat_a", title: "CLI", text: "Built.", approved: true}})
	if !strings.Contains(text, approvedPlanNote) {
		t.Errorf("%q", text)
	}
}
