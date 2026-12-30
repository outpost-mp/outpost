package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// threadTask is the task a thread was started with.
func threadTask(t *testing.T, c *Controller, chatID string) *Task {
	t.Helper()
	th := c.getChat(chatID)
	if th == nil {
		t.Fatalf("no thread %q", chatID)
	}
	th.mu.Lock()
	defer th.mu.Unlock()
	for _, m := range th.Messages {
		if len(m.Tasks) > 0 {
			return c.getTask(m.Tasks[0])
		}
	}
	t.Fatalf("no task in %+v", th.Messages)
	return nil
}

func TestTaskThreadTitle(t *testing.T) {
	for _, x := range []struct {
		prompt, owner string
		only          bool
		title, body   string
	}{
		{"Title: Dark mode\nAdd a dark mode.", "make it dark", true, "Dark mode", "Add a dark mode."},
		{"Add a dark mode to every page of the app.", "Add a dark mode please", true, "Add a dark mode please", ""},
		{"Add a dark mode.", "yes", true, "Add a dark mode", ""},
		{"Add a dark mode.", "Add a dark mode and a help page", false, "Add a dark mode", ""},
		{"Title: only a title", "", true, "Title: only a title", ""},
	} {
		title, body := taskThreadTitle(x.prompt, x.owner, x.only)
		if title != x.title || body != firstNonEmpty(x.body, x.prompt) {
			t.Errorf("%q from %q: %q, %q", x.prompt, x.owner, title, body)
		}
	}
}

func TestOwnExchange(t *testing.T) {
	u := func(s string) ChatMsg { return ChatMsg{ID: s, Role: "user", Text: s} }
	a := func(s string) ChatMsg { return ChatMsg{Role: "assistant", Text: s} }
	started := ChatMsg{Role: "assistant", Text: "Shall I go on?", Threads: []string{"t"}}
	for _, x := range []struct {
		msgs []ChatMsg
		want string
	}{
		{[]ChatMsg{u("old"), a("Fine."), u("new")}, "new"},
		{[]ChatMsg{u("old"), a("Fine."), u("make it dark"), a("Which page?"), u("all of them")}, "make it dark|all of them"},
		{[]ChatMsg{u("old"), started, u("yes")}, "yes"},
		{[]ChatMsg{u("1"), a("?"), u("2"), a("?"), u("3"), a("?"), u("4"), a("?"), u("5")}, "2|3|4|5"},
		{[]ChatMsg{u("old"), a("Shall I?"), {Role: "user", Text: "report", Auto: "1 thread"}}, ""},
		{[]ChatMsg{u("ask"), {Role: "user", Text: "a task", Threads: []string{"t"}}}, "ask"},
		{nil, ""},
	} {
		var got []string
		for _, f := range forwarded(x.msgs) {
			got = append(got, f.Text)
		}
		if s := strings.Join(got, "|"); s != x.want {
			t.Errorf("want %q, got %q", x.want, s)
		}
	}
}

func TestHandOverKeepsTheOwnersWords(t *testing.T) {
	own := []FwdMsg{{ID: "m1", Text: "Make it dark!"}}
	for _, x := range []struct {
		notes       string
		part        bool
		coord, text string
	}{
		{"make it dark", false, "", "Make it dark!"},
		{"Make it dark!\n\nThe CSS is in web.", false, "The CSS is in web.", "Make it dark!\n\n" + fwdNotesTag + "\nThe CSS is in web."},
		{"Use the tokens.", false, "Use the tokens.", "Make it dark!\n\n" + fwdNotesTag + "\nUse the tokens."},
	} {
		var m ChatMsg
		m.handOver(own, x.notes, x.part)
		if m.Coord != x.coord || m.Text != x.text || len(m.Fwd) != 1 {
			t.Errorf("%q: %+v", x.notes, m)
		}
	}
	var m ChatMsg
	m.handOver(own, "Only the header.", true)
	if !strings.HasPrefix(m.Coord, "Do only this part") || !strings.Contains(m.Coord, "Only the header.") {
		t.Errorf("a part: %q", m.Coord)
	}
	m = ChatMsg{}
	m.handOver(nil, "Look again.", false)
	if m.Text != "Look again." || m.Coord != "Look again." || m.Fwd != nil {
		t.Errorf("without words of the owner: %+v", m)
	}
	if m.addNote("(No file.)"); !strings.HasSuffix(m.Text, "(No file.)") || m.Also != "(No file.)" {
		t.Errorf("a note: %+v", m)
	}
}

// What the owner writes in a thread is known to the project chat from its list, and is told there in one line, with no answer.
func TestProjectChatKnowsWhatTheOwnerWroteInAThread(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Look at the roof")
	th := ths[0]
	freshReports(t, main)
	if s := c.projectThreadsState(p, ""); strings.Contains(s, "the owner wrote there") {
		t.Errorf("nothing was written yet: %s", s)
	}
	main.mu.Lock()
	n := len(main.Messages)
	main.mu.Unlock()
	chatDo(chatMux(c), "POST", "/api/chats/"+th.ID+"/messages", `{"text":"Use slate, not tin"}`)
	waitChatIdle(t, th, 4)
	time.Sleep(80 * time.Millisecond)
	if s := c.projectThreadsState(p, ""); !strings.Contains(s, "the owner wrote there: Use slate, not tin\n") {
		t.Errorf("the list lacks it: %s", s)
	}
	main.mu.Lock()
	defer main.mu.Unlock()
	if len(main.Messages) != n+1 || main.Messages[n].Heard == nil {
		t.Errorf("the project chat has %d messages, not %d and a line", len(main.Messages), n)
	}
}

// A task that waits for the owner is told in the project chat without a model, once, and not when it was answered.
func TestTaskNeedsIsPostedInProjectChat(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Build the parser")
	freshReports(t, main)
	tk := gapTask(t, c, p, "task_n", "", "awaiting_answers")
	tk.ChatID, tk.FromChat = ths[0].ID, true
	tk.Messages = []TaskMessage{{Role: "assistant", Kind: "questions", Questions: []Question{{Question: "Which port?"}}}}
	main.mu.Lock()
	n := len(main.Messages)
	main.mu.Unlock()
	c.threadTaskNeeds(tk)
	c.threadTaskNeeds(tk)
	waitChatIdle(t, main, n+1)
	time.Sleep(80 * time.Millisecond)
	main.mu.Lock()
	got := append([]ChatMsg(nil), main.Messages[n:]...)
	main.mu.Unlock()
	if len(got) != 1 || got[0].Role != "assistant" || got[0].Status == nil || got[0].Status.Needs != 1 || got[0].Status.Items[0].Line != "Which port?" {
		t.Fatalf("posted %+v", got)
	}
	tk.mu.Lock()
	tk.Status = "running"
	tk.mu.Unlock()
	c.threadTaskNeeds(tk)
	time.Sleep(80 * time.Millisecond)
	main.mu.Lock()
	defer main.mu.Unlock()
	if len(main.Messages) != n+1 {
		t.Errorf("an answered question was posted: %+v", main.Messages[n+1:])
	}
}

// Results still reach the project chat when its model has had its turns without the owner.
func TestResultIsToldWithoutTurnsLeft(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, ths, _ := projectWithThreads(t, "Build the parser")
	freshReports(t, main)
	main.mu.Lock()
	for i := 0; i < maxAutoSteps; i++ {
		main.Messages = append(main.Messages, ChatMsg{Role: "user", Text: "x", Auto: "1 thread"}, ChatMsg{Role: "assistant", Text: "ok"})
	}
	n := len(main.Messages)
	main.mu.Unlock()
	c.addReport(main.ID, threadReport{id: ths[0].ID, title: "Build the parser", text: "The parser is built."})
	waitChatIdle(t, main, n+1)
	main.mu.Lock()
	defer main.mu.Unlock()
	if m := main.Messages[len(main.Messages)-1]; m.Role != "assistant" || m.Status == nil || m.Status.Items[0].Line != "The parser is built." {
		t.Errorf("the last message is %+v", m)
	}
}

func TestResearchGoesToAThread(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, _, _ := projectWithThreads(t, "Other")
	main.mu.Lock()
	main.Messages = append(main.Messages, ChatMsg{ID: "q", Role: "user", Text: "Which roof lasts longest?"})
	main.mu.Unlock()
	msg, ok := c.researchAtOnce(p, main)
	if !ok || len(msg.Threads) != 1 {
		t.Fatalf("%v %+v", ok, msg)
	}
	th := c.getChat(msg.Threads[0])
	th.mu.Lock()
	if th.ParentID != main.ID || th.Messages[0].Fwd[0].Text != "Which roof lasts longest?" {
		t.Errorf("the thread is %+v", th.Messages[0])
	}
	th.mu.Unlock()
	if _, ok := c.researchAtOnce(p, th); ok {
		t.Error("a thread researches in itself")
	}
	for i := 0; i < 500; i++ {
		th.mu.Lock()
		busy := th.Busy
		th.mu.Unlock()
		if busy == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// freshReports drops what the threads' first answers left to report and makes later reports quick.
func freshReports(t *testing.T, main *Chat) {
	t.Helper()
	threadReports.Lock()
	delete(threadReports.m, main.ID)
	threadReports.Unlock()
	setThreadReportTimes(t, 10*time.Millisecond, 0)
}

func TestReportDoesNotRepeatResearch(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, ths, _ := projectWithThreads(t, "Compare queues")
	ths[0].Messages = []ChatMsg{{Role: "user", Text: "x", Coord: "Which queue is fastest?"}}
	for _, x := range []struct {
		auto, q string
		want    bool
	}{{"Research finished", "which queue is fastest", true}, {"Research finished", "Which queue is smallest?", false}, {"", "Which queue is fastest?", false}} {
		main.Messages = []ChatMsg{{Role: "user", Text: "y", Auto: x.auto}}
		if got := c.researchedAlready(main.ID, x.q); got != x.want {
			t.Errorf("%+v: %v", x, got)
		}
	}
}

func TestResolveIsForThreads(t *testing.T) {
	c, _, main, ths, _ := projectWithThreads(t, "A")
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/meta", c.handleChatMeta)
	if w := chatDo(m, "POST", "/api/chats/"+main.ID+"/meta", `{"resolved":true}`); w.Code != 400 {
		t.Errorf("the project chat: %d", w.Code)
	}
	for _, v := range []string{"true", "false"} {
		if w := chatDo(m, "POST", "/api/chats/"+ths[0].ID+"/meta", `{"resolved":`+v+`}`); w.Code != 200 || c.getChat(ths[0].ID).Resolved != (v == "true") {
			t.Errorf("%s: %d %s", v, w.Code, w.Body)
		}
	}
}

func TestFailedThreadIsTriedAgainOnce(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	old := threadRetryWait
	threadRetryWait = 10 * time.Millisecond
	t.Cleanup(func() { threadRetryWait = old })
	c, _, main, ths, _ := projectWithThreads(t, "A")
	th := ths[0]
	fail := ChatMsg{ID: "f", Role: "assistant", Error: "the node went away"}
	set := func(msgs ...ChatMsg) {
		th.mu.Lock()
		th.Messages = msgs
		th.mu.Unlock()
	}
	sent := ChatMsg{ID: "u", Role: "user", Text: "look", From: threadFrom}
	reported := func() bool {
		threadReports.Lock()
		defer threadReports.Unlock()
		b := threadReports.m[main.ID]
		return b != nil && len(b.items) > 0
	}
	freshReports(t, main)
	setThreadReportTimes(t, time.Hour, 0)
	set(sent, fail)
	c.threadAnswered(th, fail)
	began := func() bool {
		th.mu.Lock()
		defer th.mu.Unlock()
		return th.Busy != "" || th.Messages[len(th.Messages)-1].ID != "f"
	}
	if told := reported(); told && !began() { // on a loaded machine the second try may be over by now
		t.Fatal("the project chat was told before the second try")
	}
	for i := 0; ; i++ {
		th.mu.Lock()
		again := th.Busy != "" || th.Messages[len(th.Messages)-1].ID != "f"
		retried := th.Messages[0].Retried
		th.mu.Unlock()
		if again && retried {
			break
		}
		if i > 300 {
			t.Fatal("no second try")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitChatIdle(t, th, 2)
	last := ChatMsg{Role: "user", Text: "look", From: threadFrom, Retried: true}
	set(last, fail)
	if c.retryThread(th, fail) {
		t.Error("a third try")
	}
	own := sent
	own.From = ""
	set(own, fail)
	if c.retryThread(th, fail) {
		t.Error("the owner asked in the thread: the owner sees the error")
	}
	set(sent, fail)
	if c.retryThread(th, ChatMsg{ID: "f", Error: "stopped"}) || c.retryThread(th, ChatMsg{ID: "f", Error: "x", Question: "Which queue?"}) {
		t.Error("a stopped answer or a research was tried again as an answer")
	}
	if c.retryThread(th, ChatMsg{ID: "f", Error: "x", Cost: 0.1}) || c.retryThread(th, ChatMsg{ID: "f", Error: "x", Partial: "half"}) {
		t.Error("tried again after it cost money or said something")
	}
}

func TestPickedChoiceIsNotThePersonsOrder(t *testing.T) {
	c := &Controller{}
	m := ChatMsg{Role: "user", Text: "Merge https://example.local/x/pull/3", ByHand: true}
	c.markPicked(nil, true)(&m)
	if m.ByHand || len(m.NotOwnURLs) != 1 || !m.notWritten() {
		t.Fatalf("%+v", m)
	}
}

func TestNewThreadKnowsWhatWorksBeside(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Fix the parser")
	if s := c.workingBeside(p, main); s != "" {
		t.Fatal(s)
	}
	gapTask(t, c, p, "k", "", "running").ChatID = ths[0].ID
	if s := c.workingBeside(p, main); !strings.Contains(s, `"Fix the parser"`) {
		t.Fatal(s)
	}
}

func TestReportSaysTestsWereNotRun(t *testing.T) {
	for st, want := range map[string]string{"failing": "The tests still fail.", "skipped": "The tests were not run.", "passed": ""} {
		if si := taskStatusItem(&Task{ID: "x", Status: "done", TestStatus: st, Plan: &Plan{TestCommand: "go test"}}); si.Check != want {
			t.Errorf("%s: %q", st, si.Check)
		}
	}
}

// Outpost's own lines in a handed-over message are not what it asks for.
func TestNotesFromOutpostAskForNothing(t *testing.T) {
	own := []FwdMsg{{Text: "Review the parser"}}
	for _, x := range []struct {
		notes, want string
		part        bool
	}{{"Review the parser", "Review the parser", false}, {"Only the lexer.", "Only the lexer.", true}} {
		var m ChatMsg
		m.handOver(own, x.notes, x.part)
		m.addNote("(Also being worked on: fix the build.)")
		if got := m.asked(); got != x.want {
			t.Errorf("%q: %q", x.notes, got)
		}
	}
}

// A question from a thread that read a web page keeps its mark in a list no model wrote.
func TestStatusListKeepsTheOutsideMark(t *testing.T) {
	c, p, main, ths, _ := projectWithThreads(t, "Read the page", "Quiet")
	ths[0].Messages = []ChatMsg{{Role: "user", Text: "x"}, {Role: "assistant", Text: "Shall I go on?", Outside: true, At: time.Now()}}
	if post := c.statusPostFor(main.ID, []threadReport{{id: ths[0].ID, needs: true}}); !post.outside {
		t.Error("the thread's mark is lost")
	}
	if post := c.statusPostFor(main.ID, []threadReport{{id: ths[1].ID}}); post.outside {
		t.Error("marked without a reason")
	}
	tk := gapTask(t, c, p, "task_o", "", "awaiting_answers")
	tk.ChatID, tk.HoldReason = ths[1].ID, "it read a web page"
	if post := c.statusPostFor(main.ID, []threadReport{{id: ths[1].ID, needs: true}}); !post.outside {
		t.Error("the task's mark is lost")
	}
}

func TestCardAnswerReportsBack(t *testing.T) {
	if !reportsUp([]ChatMsg{{Role: "user", Text: "the first", Card: true}}) || reportsUp([]ChatMsg{{Role: "user", Text: "the first"}}) {
		t.Error("an answer given on a card in the project chat has to come back there, one typed in the thread not")
	}
}

// A task started with the Task choice is told in the project chat without asking the thread's model first.
func TestChosenTaskIsReportedOnce(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Add a flag")
	freshReports(t, main)
	tk, now := gapTask(t, c, p, "task_c", "", "failed"), time.Now()
	tk.ChatID, tk.Error, tk.Ended = ths[0].ID, "no node", &now
	setThreadReportTimes(t, time.Hour, 0)
	n := len(ths[0].Messages)
	c.taskFinishedToChat(tk)
	threadReports.Lock()
	b := threadReports.m[main.ID]
	var items []threadReport
	if b != nil {
		items = append(items, b.items...)
	}
	threadReports.Unlock()
	ths[0].mu.Lock()
	same := len(ths[0].Messages) == n && ths[0].Busy == ""
	ths[0].mu.Unlock()
	if len(items) != 1 || items[0].id != ths[0].ID || strings.Contains(items[0].text, "From Outpost") || !same {
		t.Fatalf("reported %+v, thread untouched: %v", items, same)
	}
	if post := c.statusPostFor(main.ID, items); post.Items[0].State != "failed" {
		t.Errorf("a failed task reads %+v", post.Items[0])
	}
}

func TestPinIsForThreadsAndEndsWithResolve(t *testing.T) {
	c, _, main, ths, _ := projectWithThreads(t, "A")
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/meta", c.handleChatMeta)
	if w := chatDo(m, "POST", "/api/chats/"+main.ID+"/meta", `{"pinned":true}`); w.Code != 400 {
		t.Errorf("the project chat: %d", w.Code)
	}
	for _, x := range []struct {
		body             string
		pinned, resolved bool
	}{{`{"pinned":true}`, true, false}, {`{"resolved":true}`, false, true}, {`{"pinned":true}`, true, false}, {`{"pinned":false}`, false, false}} {
		w := chatDo(m, "POST", "/api/chats/"+ths[0].ID+"/meta", x.body)
		if th := c.getChat(ths[0].ID); w.Code != 200 || th.Pinned != x.pinned || th.Resolved != x.resolved {
			t.Errorf("%s: %d pinned %v resolved %v", x.body, w.Code, th.Pinned, th.Resolved)
		}
	}
}

func TestFeedNamesTheFilesATaskWrote(t *testing.T) {
	tk := &Task{ID: "x"}
	for i := range maxFeedFiles + 3 {
		tk.touch(fmt.Sprintf("f%d.go", i))
	}
	if f := tk.feedLocked(); len(f.Files) != maxFeedFiles || f.FilesN != maxFeedFiles+3 || f.Files[0] != "f0.go" {
		t.Errorf("%+v", f)
	}
}
