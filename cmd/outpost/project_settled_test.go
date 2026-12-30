package main

import (
	"testing"
	"time"
)

// A question that asked for leave to build is over once the plan was started: the thread no longer waits and its card
// closes. Any other question stays open.
func TestStartedPlanSettlesItsQuestion(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "A")
	th := ths[0]
	asked := time.Now().Add(-time.Hour)
	for text, over := range map[string]bool{
		"Here is the plan.\nShall I go ahead?":            true,
		"Does this plan look good?":                       true,
		"Do you want me to start it?":                     true,
		"Which store?\nA. SQLite\nB. Postgres":            false,
		"Should the plan for the docs cover the API too?": false,
	} {
		th.mu.Lock()
		th.Messages = []ChatMsg{{ID: "u", Role: "user", Text: "look"}, {ID: "q", Role: "assistant", Text: text, At: asked}}
		th.mu.Unlock()
		post := c.statusPostFor(main.ID, []threadReport{{id: th.ID, title: "A", text: text}})
		if post.Items[0].State != "needs" {
			t.Fatalf("%q before approval: %+v", text, post.Items[0])
		}
		now := time.Now()
		tk := gapTask(t, c, p, "k1", "", "done")
		tk.mu.Lock()
		tk.ChatID, tk.Approved = th.ID, &now
		tk.mu.Unlock()
		if got := c.statusPostFor(main.ID, []threadReport{{id: th.ID, title: "A", text: text}}).Items[0].State; (got != "needs") != over {
			t.Errorf("%q after approval: %s", text, got)
		}
		main.mu.Lock()
		main.Messages = append(main.Messages, ChatMsg{ID: newID("m"), Role: "assistant", Status: post})
		i := len(main.Messages) - 1
		main.mu.Unlock()
		if a := cardOf(t, c, main, i); a == nil || a.Closed != over {
			t.Errorf("%q card: %+v", text, a)
		}
		// asked after the plan was started: a new question
		th.mu.Lock()
		th.Messages[1].At = now.Add(time.Minute)
		th.mu.Unlock()
		if a := cardOf(t, c, main, i); a == nil || a.Closed {
			t.Errorf("%q asked later: %+v", text, a)
		}
		c.mu.Lock()
		delete(c.tasks, "k1")
		c.mu.Unlock()
	}
}

// The thread of a finished task carries on by itself only when nothing else of its project chat is at work: it would
// start the other parts of the request a second time. The project chat is told instead.
func TestFinishedTaskLeavesOtherPartsToTheProjectChat(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "mean", "command line")
	mine := gapTask(t, c, p, "k1", "", "done")
	mine.ChatID, mine.FromChat, mine.Round = ths[0].ID, true, 1
	other := gapTask(t, c, p, "k2", "", "queued")
	other.ChatID = ths[1].ID
	if !c.othersAtWork(mine) {
		t.Fatal("a waiting task of another thread was not seen")
	}
	th := ths[0]
	th.mu.Lock()
	n := len(th.Messages)
	th.mu.Unlock()
	freshReports(t, main)
	c.taskFinishedToChat(mine)
	th.mu.Lock()
	if len(th.Messages) != n {
		t.Errorf("the thread was asked to carry on: %+v", th.Messages[n:])
	}
	th.mu.Unlock()
	threadReports.Lock()
	b := threadReports.m[main.ID]
	if b == nil || len(b.items) != 1 || !b.items[0].worked {
		t.Errorf("the project chat was not told: %+v", b)
	}
	threadReports.Unlock()
	other.mu.Lock()
	other.Status = "done"
	other.mu.Unlock()
	if c.othersAtWork(mine) {
		t.Fatal("nothing else is at work")
	}
}
