package main

import (
	"strings"
	"testing"
	"time"
)

// A local model wrote [task] … [/task] for [start task]: the chat showed it and started nothing, saying nothing.
func TestProjectShortAndUnreadBlocks(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	dropThreadReportsAtCleanup(t, c)
	retireTasksAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.slot <- struct{}{} // the tasks wait
	ch := g.start(t, `{"text":"hello","project_id":"proj_a"}`, "sA")
	scope := offerScope{project: p}
	t.Cleanup(func() { waitThreadsIdle(t, c) })

	for _, text := range []string{
		"On it.\n[task]\nAdd a readme\n[/task]",
		"On it.\n  [ Task ]\nAdd a licence file\n  [/TASK]\nMore soon.",
	} {
		m := c.projectBlocks(p, ch.ID, text, scope, false)
		if len(m.Threads) != 1 || strings.Contains(m.Text, "[") || strings.Contains(m.Text, unreadBlockNote) {
			t.Fatalf("%q: %+v", text, m)
		}
	}

	m := c.projectBlocks(p, ch.ID, "[task]\nAdd a readme\nWhich format?\nA. JSON\nB. CSV", scope, false)
	if _, q, ok := splitAsk(m.Text); !ok || len(q.Options) != 2 {
		t.Errorf("the question under an unread block is no card: %q", m.Text)
	}
	for _, text := range []string{
		"[task]\nAdd a readme",
		"[task] Add a readme [/task]",
		"[start-job]\nx\n[/start-job]\n[new task]\nAdd a readme\n[/new task]",
		"<task>\nAdd a readme\n</task>",
		"**[Create Task]**\nAdd a readme",
		"[start research]\nHow?",
	} {
		m := c.projectBlocks(p, ch.ID, text, scope, false)
		if len(m.Threads)+len(m.Tasks) != 0 || !strings.HasPrefix(m.Text, unreadBlockNote) {
			t.Errorf("%q: %+v", text, m)
		}
	}

	// Inside another block it is that block's text.
	for _, text := range []string{
		"[start thread]\nTitle: Check parser\nBrief: explain this format:\n[task]\nAdd a readme\n[/task]\n[/start thread]",
		"[start task]\n[task]\nAdd a readme\n[/task]\n[/start task]",
	} {
		m := c.projectBlocks(p, ch.ID, text, scope, false)
		if len(m.Threads) != 1 || strings.Contains(m.Text, "[") {
			t.Errorf("%q: %+v", text, m)
		}
	}
	// A stray closing tag after a block that was read is not a block.
	if m = c.projectBlocks(p, ch.ID, "[start task]\nAdd tests\n[/start task]\n[/task]", scope, false); strings.Contains(m.Text, unreadBlockNote) {
		t.Errorf("stray closer: %q", m.Text)
	}

	// Words about the tags, quotations, lists and links start nothing and need no line above them.
	for _, text := range []string{
		"Write [task] and then [/task] around the work.",
		"```\n[task]\nAdd a readme\n[/task]\n```",
		"> [task]\n> Add a readme\n> [/task]",
		"- [ ] task one\n- [x] research two",
		"[Task list](https://example.local/tasks)",
		"[tasks]\nworkers = 2",
		"[task] opens the block, and the work goes below it.",
		"The format:\n\n    [task]\n    Add a readme\n    [/task]",
		"[Research](https://example.local/r) has the details.",
		"[task]: https://example.local/t",
		"[Task] Add a readme - done\n[Research] Compare formats - open",
	} {
		m := c.projectBlocks(p, ch.ID, text, scope, false)
		if len(m.Threads)+len(m.Tasks) != 0 || m.Text != text {
			t.Errorf("%q: %+v", text, m)
		}
	}
}

// In a project conversation list_tasks lists that project's tasks only; a typed /tasks lists all.
func TestProjectListTasks(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	ch := g.start(t, `{"text":"hello","project_id":""}`, "sA")
	uid := ownerID(c.chatOwnerOf(ch.ID))
	c.mu.Lock()
	c.tasks["t_in"] = &Task{ID: "t_in", Title: "inside", Status: "done", ProjectID: "proj_a", Owner: uid}
	c.tasks["t_out"] = &Task{ID: "t_out", Title: "outside", Status: "done", ProjectID: "proj_b", Owner: uid}
	c.mu.Unlock()
	got := c.listProjectTasks(10, uid, "proj_a")
	if !strings.Contains(got, "t_in") || strings.Contains(got, "t_out") || !strings.Contains(got, "1 more belong elsewhere") {
		t.Errorf("project list: %q", got)
	}
	if got = c.listProjectTasks(10, uid, "proj_c"); !strings.HasPrefix(got, "This project has no tasks yet.") {
		t.Errorf("empty project: %q", got)
	}
	if got = c.listTasksFor(10, uid, false); !strings.Contains(got, "t_in") || !strings.Contains(got, "t_out") {
		t.Errorf("all: %q", got)
	}
}

// A 35B model said twice that it had started a task, with no block at all: nothing said otherwise.
func TestProjectStartClaimWithoutBlock(t *testing.T) {
	for text, want := range map[string]bool{
		"I started a task to add the `mode(xs)` function and fix `mean()`.": true,
		"Starting one task to cover both (same files).":                     true,
		"Good idea. I’ve just created a new thread for the review.":         true,
		"I'm starting a task now.":                                          true,
		"**Starting a task** for that.":                                     true,
		"Sure, starting a research thread on it.":                           true,
		"I already started a task for this.":                                false,
		"I started a task for that earlier; it is done.":                    false,
		"I have not started a task yet.":                                    false,
		"Shall I start a task for it?":                                      false,
		"I can start a thread if you like.":                                 false,
		"Starting the server takes a minute.":                               false,
		"> I started a task.\nThat line is from the log.":                   false,
		"The program starts a thread for each request.":                     false,
	} {
		if got := claimsStart(text); got != want {
			t.Errorf("claimsStart(%q) = %v", text, got)
		}
	}
	g := newChatRig(t)
	c := g.c
	dropThreadReportsAtCleanup(t, c)
	retireTasksAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	p.slot <- struct{}{} // the tasks wait
	ch := g.start(t, `{"text":"fix mean","project_id":"proj_a"}`, "sA")
	scope := offerScope{project: p}
	if m := c.projectBlocks(p, ch.ID, "I started a task to fix it.", scope, false); !strings.HasPrefix(m.Text, startedNothingNote) {
		t.Errorf("claim: %q", m.Text)
	}
	if m := c.projectBlocks(p, ch.ID, "I started a task to fix it.\n[start task]\nFix mean\n[/start task]", scope, false); strings.Contains(m.Text, startedNothingNote) {
		t.Errorf("with a task: %q", m.Text)
	}
}

// waitThreadsIdle waits for the answers of the threads a test started: one that ends later would save into the
// test's folder while that is removed.
func waitThreadsIdle(t *testing.T, c *Controller) {
	t.Helper()
	for i := 0; i < 3000; i++ {
		c.chatMu.Lock()
		var all []*Chat
		for _, ch := range c.chats {
			all = append(all, ch)
		}
		c.chatMu.Unlock()
		busy := false
		for _, ch := range all {
			ch.mu.Lock()
			busy = busy || ch.Busy != ""
			ch.mu.Unlock()
		}
		if !busy {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("a thread stayed busy")
}
