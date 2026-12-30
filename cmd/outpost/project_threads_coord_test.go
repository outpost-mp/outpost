package main

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSplitToThreadBlocks(t *testing.T) {
	text := "Passing it on.\n\n[to thread]\nThread: Review the README\nMessage: also check the LICENSE\nand the NOTICE.\n[/to thread]\n" +
		"[TO THREAD]\nthread: chat_abc\nsay hello\n[/to thread]\n" +
		"[to thread]\nMessage: no thread named\n[/to thread]\n[to thread]\nThread: only a name\n[/to thread]"
	rest, got := splitToThreadBlocks(text)
	if rest != "Passing it on." {
		t.Fatalf("rest %q", rest)
	}
	if len(got) != 2 {
		t.Fatalf("%d blocks: %+v", len(got), got)
	}
	if got[0].ref != "Review the README" || got[0].message != "also check the LICENSE\nand the NOTICE." {
		t.Fatalf("first %+v", got[0])
	}
	if got[1].ref != "chat_abc" || got[1].message != "say hello" {
		t.Fatalf("second %+v", got[1])
	}
}

// setThreadReportTimes sets how long thread answers are collected (and, when hold is not 0, how long
// finished work is held) until the test ends. An answer goroutine of an earlier test may still be
// on its way to addReport, which reads these under the batch lock, as flushThreadReports does; so
// they are written under that lock, never bare (GD-3).
func setThreadReportTimes(t *testing.T, window, hold time.Duration) {
	t.Helper()
	threadReports.Lock()
	oldW, oldH := threadReportWindow, statusHoldMax
	threadReportWindow = window
	if hold != 0 {
		statusHoldMax = hold
	}
	threadReports.Unlock()
	t.Cleanup(func() {
		threadReports.Lock()
		threadReportWindow, statusHoldMax = oldW, oldH
		threadReports.Unlock()
	})
}

// dropThreadReportsAtCleanup ends a test's thread reports with the test. A report waits 20 seconds
// by default, long after the test: its timer then posted into the project chat of a controller
// whose temp folder was gone, which made the folder again and started a model call in the middle
// of other tests (GD-4). The waiting batches are dropped, and the controller forgets its chats so
// that an answer still on its way has no project chat to report to and saves nothing more.
func dropThreadReportsAtCleanup(t *testing.T, c *Controller) {
	t.Helper()
	t.Cleanup(func() {
		c.chatMu.Lock()
		old := c.chats
		c.chats = map[string]*Chat{}
		c.chatMu.Unlock()
		for _, ch := range old { // a report being noted right now is saved first; nothing is saved after this
			ch.mu.Lock()
			ch.deleted = true
			if ch.cancel != nil { // an answer or research that nothing else will end
				ch.cancel()
			}
			ch.mu.Unlock()
		}
		threadReports.Lock()
		for id, b := range threadReports.m {
			if b.c == c {
				delete(threadReports.m, id)
			}
		}
		threadReports.Unlock()
	})
}

// projectWithThreads makes a project chat that has started the given threads, all idle.
func projectWithThreads(t *testing.T, titles ...string) (*Controller, *Project, *Chat, []*Chat, *[]InferenceSpec) {
	t.Helper()
	c := chatController(t)
	dropThreadReportsAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_c", "coord")
	specs := new([]InferenceSpec)
	var mu sync.Mutex
	fakeInferNode(t, c, "n", specs, &mu)
	m := chatMux(c)
	id := newChatID(t, chatDo(m, "POST", "/api/chats", `{"project_id":"proj_c","text":"hello"}`))
	main := c.getChat(id)
	waitChatIdle(t, main, 2)
	var blocks []threadBlock
	for _, ti := range titles {
		blocks = append(blocks, threadBlock{title: ti, brief: "Look into " + ti})
	}
	ids, err := c.startProjectThreads(p, id, blocks, false)
	if err != nil {
		t.Fatal(err)
	}
	var ths []*Chat
	for _, tid := range ids {
		th := c.getChat(tid)
		waitChatIdle(t, th, 2)
		ths = append(ths, th)
	}
	// An answer is idle a moment before its report is noted in the project chat, which writes the chat file: wait for
	// that, so a test may then set up the chat by hand.
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		main.mu.Lock()
		n := len(main.Unreported)
		main.mu.Unlock()
		if n == len(ths) {
			break
		}
	}
	return c, p, main, ths, specs
}

// A closing tag the model forgot does not lose the message; text about the blocks is not a message.
func TestSplitUnclosedToThreadBlocks(t *testing.T) {
	for name, tc := range map[string]struct {
		text, rest string
		want       []toThreadBlock
	}{
		"at the end": {"Passing it on.\n[to thread]\nThread: Review e…\nMessage: check the LICENSE", "Passing it on.",
			[]toThreadBlock{{"Review e…", "check the LICENSE"}}},
		"the first of two": {"[to thread]\nThread: A\nMessage: one\n\n[to thread]\nThread: B\nMessage: two\n[/to thread]\nDone.", "Done.",
			[]toThreadBlock{{"A", "one"}, {"B", "two"}}},
		"both": {"<to_thread>\nThread: A\nMessage: one\n<to_thread>\nThread: B\nMessage: two", "",
			[]toThreadBlock{{"A", "one"}, {"B", "two"}}},
		"closed on its line": {"[to thread]\nThread: A\nMessage: one [/to thread]\nThread: B\nMessage: no", "Thread: B\nMessage: no",
			[]toThreadBlock{{"A", "one"}}},
		"no message line": {"Use\n[to thread]\nThread: A", "Use\n[to thread]\nThread: A", nil},
		"in a sentence":   {"I would write [to thread] with\nThread: A\nMessage: b", "I would write [to thread] with\nThread: A\nMessage: b", nil},
	} {
		rest, got := splitToThreadBlocks(tc.text)
		if rest != tc.rest || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q %+v", name, rest, got)
		}
	}
}

// The names local models give a thread: its whole title where Outpost shows it cut short, or a few of its words. A
// name with a word no title has finds nothing, also when the project has one thread only.
func TestFindThreadByOtherNames(t *testing.T) {
	long := "Review the whole parser module and write up how it handles errors, with examples"
	c, p, _, ths, _ := projectWithThreads(t, chatTitle(long))
	if th := ths[0]; !strings.HasSuffix(th.Title, "…") {
		t.Fatalf("the title is not cut: %q", th.Title)
	}
	check := func(want map[string]bool) {
		t.Helper()
		for ref, ok := range want {
			th, err := c.findThread(p, p.Owner, ref)
			if (err == nil) != ok || ok && th.ID != ths[0].ID {
				t.Errorf("%q: %v %v", ref, th, err)
			}
		}
	}
	names := map[string]bool{long: true, long + ".": true, "Review the whole parser...": true, "the parser review thread": true, "review thread": true,
		"the thread": true, "the docs thread": false, "Review the README": false, "chat_gone": false, "…": false, "none": false,
		"Review the whole parser module": true, "Review the whole parser module and the docs": false}
	check(names)
	ids, err := c.startProjectThreads(p, ths[0].ParentID, []threadBlock{{title: "Speed test", brief: "Measure it"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	waitChatIdle(t, c.getChat(ids[0]), 2)
	names["the thread"] = false // now it could be either
	check(names)
}

func TestFindThread(t *testing.T) {
	c, p, _, ths, _ := projectWithThreads(t, "Review the README", "Review the parser", "Speed test")
	for ref, want := range map[string]string{
		ths[2].ID:                        ths[2].ID,
		"speed test":                     ths[2].ID,
		"parser":                         ths[1].ID,
		"\"Review the README\"":          ths[0].ID,
		"Speed test (" + ths[2].ID + ")": ths[2].ID,
	} {
		th, err := c.findThread(p, p.Owner, ref)
		if err != nil || th.ID != want {
			t.Fatalf("%q: %v %v", ref, th, err)
		}
	}
	if _, err := c.findThread(p, p.Owner, "review"); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatalf("ambiguous: %v", err)
	}
	if _, err := c.findThread(p, p.Owner, "nothing like it"); err == nil || !strings.Contains(err.Error(), "no thread") {
		t.Fatalf("none: %v", err)
	}
	if _, err := c.findThread(p, p.Owner, ""); err == nil {
		t.Fatal("empty reference matched")
	}
}

// A [to thread] block sends a follow-up into the existing thread (no duplicate), marks it as coming
// from the project chat, and a block that matches nothing is noted on the answer.
func TestProjectChatSendsToThread(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0) // keep the report out of this test
	c, p, main, ths, _ := projectWithThreads(t, "Review the README")
	m := chatMux(c)
	body, _ := json.Marshal(map[string]any{"text": "[to thread]\nThread: review the readme\nMessage: also check the LICENSE\n[/to thread]\n[to thread]\nThread: ghost\nMessage: hi\n[/to thread]"})
	chatDo(m, "POST", "/api/chats/"+main.ID+"/messages", string(body))
	waitChatIdle(t, main, 4)
	th := ths[0]
	waitChatIdle(t, th, 4)
	th.mu.Lock()
	sent := th.Messages[2]
	th.mu.Unlock()
	if sent.Role != "user" || sent.From != threadFrom || sent.Coord != "also check the LICENSE" {
		t.Fatalf("follow-up %+v", sent)
	}
	main.mu.Lock()
	ans := main.Messages[3]
	main.mu.Unlock()
	if len(ans.Threads) != 1 || ans.Threads[0] != th.ID || len(ans.SentTo) != 1 || ans.SentTo[0] != th.ID || strings.Contains(ans.Text, "[to thread]") {
		t.Fatalf("answer %+v", ans)
	}
	if !strings.Contains(ans.Note, `Not sent: no thread called "ghost"`) {
		t.Fatalf("note %q", ans.Note)
	}
	if n := len(c.projectThreads(p, p.Owner)); n != 1 {
		t.Fatalf("%d threads, a duplicate was started", n)
	}
	// A thread cannot send into threads.
	if ids, note := c.sendToThreads(p, th.ID, p.Owner, []toThreadBlock{{ref: "x", message: "y"}}, false); len(ids) != 0 || note == "" {
		t.Fatalf("thread sent: %v %q", ids, note)
	}
}

// Threads that answer close together reach the project chat as one message; what the owner types into
// a thread does not report upward.
func TestThreadAnswersReportedOnce(t *testing.T) {
	setThreadReportTimes(t, 1500*time.Millisecond, 0)
	c, p, main, ths, _ := projectWithThreads(t, "First look", "Second look")
	waitFor := func(n int) {
		t.Helper()
		for i := 0; i < 500; i++ {
			main.mu.Lock()
			busy, got := main.Busy, len(main.Messages)
			main.mu.Unlock()
			if busy == "" && got == n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("project chat never reached %d messages", n)
	}
	waitFor(4) // hello + answer, then one report + its answer
	time.Sleep(2500 * time.Millisecond)
	main.mu.Lock()
	n := len(main.Messages)
	rep := main.Messages[2]
	main.mu.Unlock()
	if n != 4 {
		main.mu.Lock()
		for _, m := range main.Messages {
			t.Logf("%s auto=%q %q", m.Role, m.Auto, clip(m.Text, 60))
		}
		main.mu.Unlock()
		t.Fatalf("%d messages, want one combined report", n)
	}
	if rep.Status == nil || len(rep.Status.Items) != 2 || rep.Status.Summary != "Nothing needs you right now." {
		t.Fatalf("status %+v", rep.Status)
	}
	if rep.Role != "user" || rep.Auto != "2 threads" || !strings.Contains(rep.Text, "First look") || !strings.Contains(rep.Text, "Second look") || !strings.Contains(rep.Text, "From Outpost") {
		t.Fatalf("report %+v", rep)
	}
	// The owner types into a thread: no report, only one line about it that nobody answers (project_note.go).
	chatDo(chatMux(c), "POST", "/api/chats/"+ths[0].ID+"/messages", `{"text":"thanks, one more thing"}`)
	waitChatIdle(t, ths[0], 4)
	time.Sleep(2500 * time.Millisecond)
	main.mu.Lock()
	n = len(main.Messages)
	heard := main.Messages[n-1].Heard
	main.mu.Unlock()
	if n != 5 || heard == nil || heard.Said[0] != "thanks, one more thing" {
		t.Fatalf("an owner message in a thread reported upward (%d messages)", n)
	}
	_ = p
}

func TestThreadReportText(t *testing.T) {
	l, txt := threadReportText([]threadReport{{id: "chat_1", title: "A", text: "found x"}})
	if l != "Thread answered: A" || !strings.Contains(txt, "found x") || !strings.Contains(txt, "chat_1") {
		t.Fatalf("%q %q", l, txt)
	}
	l, txt = threadReportText([]threadReport{{id: "chat_1", title: "A", text: "found x"}, {id: "chat_2", title: "B", errText: "no node"}})
	if l != "2 threads answered" || !strings.Contains(txt, "could not answer: no node") {
		t.Fatalf("%q %q", l, txt)
	}
}

func TestReportsUp(t *testing.T) {
	u := func(from, auto string) ChatMsg { return ChatMsg{Role: "user", From: from, Auto: auto} }
	a := ChatMsg{Role: "assistant"}
	for _, c := range []struct {
		msgs []ChatMsg
		want bool
	}{
		{[]ChatMsg{u(threadFrom, ""), a}, true},
		{[]ChatMsg{u(threadFrom, ""), a, u("", "Task finished"), a}, true},
		{[]ChatMsg{u(threadFrom, ""), a, u("", ""), a}, false}, // the owner took over
		{[]ChatMsg{u("", ""), a}, false},
		{[]ChatMsg{u("", ""), a, u("", "Task finished"), a}, true}, // work that ended is told whoever started it
	} {
		if got := reportsUp(c.msgs); got != c.want {
			t.Fatalf("%+v: %v", c.msgs, got)
		}
	}
}

// read_thread and the fallback show what a thread holds; the state notes a thread that asked a question.
func TestReadThreadAndState(t *testing.T) {
	c, p, _, ths, _ := projectWithThreads(t, "Review the README", "Speed test")
	th := ths[0]
	th.mu.Lock()
	th.Messages = append(th.Messages, ChatMsg{Role: "user", Text: "which file first?"}, ChatMsg{Role: "assistant", Text: "Should I start with the **README**?"})
	th.mu.Unlock()
	out := c.threadTranscript(p, p.Owner, "readme")
	for _, want := range []string{"Review the README", "waiting on the owner", "Look into Review the README", "Should I start"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if s := c.threadTranscript(p, p.Owner, "ghost"); !strings.HasPrefix(s, "error: no thread") {
		t.Fatalf("%q", s)
	}
	st := c.projectThreadsState(p, p.Owner)
	if !strings.Contains(st, "Review the README ("+th.ID+") [waiting on the owner]") || !strings.Contains(st, "Speed test ("+ths[1].ID+") [answered]") {
		t.Fatalf("state:\n%s", st)
	}
	if got := c.namedThreads(p, p.Owner, "what did the speed test thread find?"); !strings.Contains(got, "Look into Speed test") || strings.Contains(got, "Should I start") {
		t.Fatalf("named: %q", got)
	}
	if c.namedThreads(p, p.Owner, "unrelated question") != "" {
		t.Fatal("named threads for an unrelated question")
	}
	// The tool reaches the same text, and only the project chat has it.
	pr := &projectReads{thread: func(ref string) string { return c.threadTranscript(p, p.Owner, ref) }}
	names := map[string]bool{}
	for _, tl := range pr.tools() {
		names[tl.Name] = true
	}
	if !names["read_thread"] || (&projectReads{}).tools()[len((&projectReads{}).tools())-1].Name == "read_thread" {
		t.Fatalf("tools %v", names)
	}
}
