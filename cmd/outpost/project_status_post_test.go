package main

import (
	"strings"
	"testing"
	"time"
)

func TestStatusLine(t *testing.T) {
	for in, want := range map[string]string{
		"## Result\n\n**Done.** The tests pass. More here.": "Done.",
		"- [PR 12](https://x/y) is open and green":          "PR 12 is open and green",
		"No full stop at all":                               "No full stop at all",
		"Version 1.2.3 works. Next":                         "Version 1.2.3 works.",
		"2 threads finished. Fine":                          "2 threads finished.",
	} {
		if got := statusLine(in); got != want {
			t.Errorf("statusLine(%q) = %q, want %q", in, got, want)
		}
	}
	if got := lastQuestion("I checked it. Should I also fix the parser?"); got != "Should I also fix the parser?" {
		t.Errorf("lastQuestion = %q", got)
	}
	if got := prLinkRe.FindAllString("see https://github.com/example/repo/pull/12 and https://github.com/example/repo/issues/3", -1); len(got) != 1 {
		t.Errorf("PR links %v", got)
	}
}

// Finished work is held while another thread the project chat briefed is still answering, and posted
// with that thread under "still working" once statusHoldMax has passed; a waiting question posts at once.
func TestStatusPostHoldsWhileWorking(t *testing.T) {
	// No wall-clock upper bounds here (GD-5): a runner that stalls for a second must not fail it.
	// While the two threads are started the hold keeps its long default, so their first answers
	// come as one report however far apart they are.
	setThreadReportTimes(t, 200*time.Millisecond, 0)
	c, _, main, ths, _ := projectWithThreads(t, "First look", "Second look")
	waitChatIdle(t, main, 4) // the two threads' first answers, reported together
	const hold = 900 * time.Millisecond
	setThreadReportTimes(t, 200*time.Millisecond, hold)
	// The second thread is busy again with something the project chat sent it.
	ths[1].mu.Lock()
	ths[1].Messages = append(ths[1].Messages, ChatMsg{ID: "m_x", Role: "user", From: threadFrom, Text: "more"})
	ths[1].Busy = "answering"
	ths[1].mu.Unlock()
	start := time.Now()
	c.addReport(main.ID, threadReport{id: ths[0].ID, title: "First look", text: "All good. See https://github.com/example/repo/pull/7 for it."})
	waitChatIdle(t, main, 6)
	main.mu.Lock()
	rep := main.Messages[4]
	main.mu.Unlock()
	// The message's own time says when it was posted, however late this test looks.
	if held := rep.At.Sub(start); held < hold {
		t.Fatalf("posted after %v while another thread was working, before the hold ran out", held)
	}
	st := rep.Status
	if st == nil || len(st.Items) != 2 || rep.Auto != "2 threads" {
		t.Fatalf("status %+v auto %q", st, rep.Auto)
	}
	if st.Items[0].State != "done" || st.Items[0].Line != "All good." || len(st.Items[0].PRs) != 1 || st.Items[1].State != "working" || st.Items[1].ID != ths[1].ID {
		t.Fatalf("items %+v", st.Items)
	}
	if !strings.Contains(rep.Text, "Still working: thread \"Second look\"") {
		t.Fatalf("model not told about the working thread: %q", rep.Text)
	}
	// A question for the owner is not held. The hold is long again: a held question would not be
	// posted before the wait below gives up.
	setThreadReportTimes(t, 200*time.Millisecond, 10*time.Minute)
	c.addReport(main.ID, threadReport{id: ths[0].ID, title: "First look", text: "Done. Should I also fix it?"})
	ths[0].mu.Lock()
	ths[0].Messages = append(ths[0].Messages, ChatMsg{ID: "m_q", Role: "assistant", Text: "Done. Should I also fix it?"})
	ths[0].mu.Unlock()
	waitChatIdle(t, main, 8)
	main.mu.Lock()
	rep = main.Messages[6]
	main.mu.Unlock()
	if rep.Status == nil || rep.Status.Summary != "One thing needs you." || rep.Status.Items[0].State != "needs" || rep.Status.Items[0].Line != "Should I also fix it?" {
		t.Fatalf("needs status %+v", rep.Status)
	}
	ths[1].mu.Lock()
	stillWorking := ths[1].Busy == "answering"
	ths[1].mu.Unlock()
	if !stillWorking || len(rep.Status.Items) != 2 || rep.Status.Items[1].State != "working" {
		t.Fatalf("test set-up: the question was posted with nothing to hold it for: %+v", rep.Status.Items)
	}
}

// A task the project chat started is reported through the same batch, with its result and PR.
func TestStatusPostTask(t *testing.T) {
	setThreadReportTimes(t, 100*time.Millisecond, 0)
	c, p, main, _, _ := projectWithThreads(t)
	tk := &Task{ID: "t_1", Title: "Fix the parser", Status: "done", TestStatus: "passed", ProjectID: p.ID, ChatID: main.ID, FromChat: true, Round: 1, Owner: p.Owner}
	tk.Messages = append(tk.Messages, TaskMessage{Role: "event", Kind: "event", Text: "Pull request: https://github.com/example/repo/pull/2"})
	c.mu.Lock()
	c.tasks[tk.ID] = tk
	c.mu.Unlock()
	c.taskFinishedToChat(tk)
	waitChatIdle(t, main, 4)
	main.mu.Lock()
	rep := main.Messages[2]
	main.mu.Unlock()
	if rep.Auto != "1 task" || rep.Status == nil || len(rep.Status.Items) != 1 {
		t.Fatalf("report %q %+v", rep.Auto, rep.Status)
	}
	it := rep.Status.Items[0]
	if it.Kind != "task" || it.State != "done" || it.Line != "Done, and the tests pass." || len(it.PRs) != 1 || !strings.Contains(rep.Text, "Carry on with the owner's original request") {
		t.Fatalf("item %+v text %q", it, rep.Text)
	}
}

func TestStatusPostReviewFixes(t *testing.T) {
	if got := lastQuestion("Checked. (Should I fix it?)"); got != "Should I fix it?" {
		t.Errorf("lastQuestion = %q", got)
	}
	threads := &StatusPost{Items: []StatusItem{{Kind: "thread", State: "done"}, {Kind: "task", State: "working"}}}
	if threads.hasTaskResult() {
		t.Error("a working task is not a result")
	}
	if !(&StatusPost{Items: []StatusItem{{Kind: "task", State: "failed"}}}).hasTaskResult() {
		t.Error("a failed task is a result")
	}
}

// A status post about threads only keeps the guard: task blocks written in answer to it are not started.
func TestStatusPostThreadsOnlyDropsTasks(t *testing.T) {
	c, _, main, _, _ := projectWithThreads(t)
	main.mu.Lock()
	main.Messages = append(main.Messages, ChatMsg{ID: "m_s", Role: "user", Auto: "2 threads", Status: &StatusPost{Items: []StatusItem{{Kind: "thread", State: "done"}, {Kind: "thread", State: "done"}}}})
	main.mu.Unlock()
	asks, _, note := c.routeBlocks(main.ID, []string{"refactor everything"}, nil)
	if len(asks) != 0 || note == "" {
		t.Fatalf("tasks started after a threads-only report: %v %q", asks, note)
	}
	main.mu.Lock()
	main.Messages[len(main.Messages)-1].Status.Items[1] = StatusItem{Kind: "task", State: "done"}
	main.mu.Unlock()
	if asks, _, _ := c.routeBlocks(main.ID, []string{"next step"}, nil); len(asks) != 1 {
		t.Fatalf("a task report may carry on: %v", asks)
	}
}

// The summary is about everything that waits for the owner, not only what is on the list.
func TestStatusPostNamesWhatWaitsFromBefore(t *testing.T) {
	c, p, main, _, _ := projectWithThreads(t)
	old := &Task{ID: "t-old", Owner: main.Owner, ProjectID: p.ID, ChatID: main.ID, Title: "Add median to old_notes.txt", Status: "awaiting_approval", Created: time.Now()}
	done := &Task{ID: "t-done", Owner: main.Owner, ProjectID: p.ID, ChatID: main.ID, Title: "Write the docs", Status: "done", Created: time.Now()}
	c.mu.Lock()
	c.tasks[old.ID], c.tasks[done.ID] = old, done
	c.mu.Unlock()
	post := c.statusPostFor(main.ID, []threadReport{{id: done.ID, task: done}})
	want := `Still waiting for you from before: "Add median to old_notes.txt".`
	if post.Summary != want || post.Needs != 0 || len(post.Items) != 1 {
		t.Fatalf("%q, %d need, %d items", post.Summary, post.Needs, len(post.Items))
	}
	if !strings.Contains(post.modelNote(), want) {
		t.Error("the model is not told: ", post.modelNote())
	}
	// Once it is on the list it is counted there, and not named a second time.
	post = c.statusPostFor(main.ID, []threadReport{{id: old.ID, task: old}})
	if post.Summary != "One thing needs you." || post.Waiting != "" {
		t.Errorf("%q %q", post.Summary, post.Waiting)
	}
}

func TestStripMarksKeepsNames(t *testing.T) {
	for in, want := range map[string]string{
		"Removed old_notes.txt.": "Removed old_notes.txt.", "_Done_ now": "Done now", "__init__.py is fixed": "__init__.py is fixed",
		"**__Bold__** and _two words_.": "Bold and two words.", "## `a_b` > c": " a_b  c",
	} {
		if got := stripMarks(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// A model that reads the owner's "plan first" above the built work is told that they approved the plan, and that
// Outpost ran the tests itself.
func TestTaskDigestSaysApprovedAndTested(t *testing.T) {
	task := &Task{ID: "t1", Title: "CLI", Status: "done", Round: 1, TestStatus: "passed", TestRan: "`python3 -m unittest` on node1"}
	got := taskDigest(task, task.ID, task.Title, task.Status)
	if strings.Contains(got, "approved") || !strings.Contains(got, "Outpost ran the tests itself (`python3 -m unittest` on node1), and they passed.") {
		t.Error(got)
	}
	task.addMsg(TaskMessage{Role: "event", Kind: "event", Text: planApprovedEvent + "."})
	if got = taskDigest(task, task.ID, task.Title, task.Status); !strings.Contains(got, "approved it, and only then was it built") {
		t.Error(got)
	}
}

func TestApprovedPlanEvent(t *testing.T) {
	for text, want := range map[string]bool{
		planApprovedEvent + ".": true, planApprovedEvent + " with a $2 cap.": true, editedPlanEvent: true,
		planApprovedEvent + " again; it runs from the start as request 2.": false, "Started on its own.": false,
	} {
		if approvedPlanEvent(text) != want {
			t.Errorf("%q", text)
		}
	}
}

// What waits from before and read outside text is counted, not quoted, so the post is not marked for it.
func TestStatusPostCountsOutsideWork(t *testing.T) {
	c, _, main, ths, _ := projectWithThreads(t, "Read the page", "Quiet")
	ths[0].Messages = []ChatMsg{{Role: "user", Text: "x"}, {Role: "assistant", Text: "Shall I go on?", Outside: true, At: time.Now()}}
	post := c.statusPostFor(main.ID, []threadReport{{id: ths[1].ID}})
	if post.outside || post.Summary != "Still waiting for you from before: 1 thread or task." {
		t.Errorf("%v %q", post.outside, post.Summary)
	}
}
