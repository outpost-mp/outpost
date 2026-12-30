package main

// Reports and messages between a project chat and its threads that were lost or got wrong on the way.

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func fastContinue(t *testing.T, wait time.Duration) {
	t.Helper()
	p, w := continuePoll, continueWait
	continuePoll, continueWait = time.Millisecond, wait
	t.Cleanup(func() { continuePoll, continueWait = p, w })
}

func busy(ch *Chat, b string) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	ch.Busy = b
}

func hasMsg(ch *Chat, want string) bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return slices.ContainsFunc(ch.Messages, func(m ChatMsg) bool { return strings.Contains(m.Text, want) })
}

// restart does to the chats what a restart does: what was only in memory is gone, the files are read again.
func restart(t *testing.T, c *Controller) {
	t.Helper()
	for _, ch := range c.allChats() {
		ch.mu.Lock()
		ch.deleted = true // whatever still waits on the old copy gives up
		ch.mu.Unlock()
	}
	// The old reports' goroutines end before the files are read again: after a real restart there are none.
	waitUntil(t, "the old reports to end", func() bool {
		threadReports.Lock()
		defer threadReports.Unlock()
		clear(threadReports.m)
		return len(threadReports.way) == 0
	})
	time.Sleep(100 * time.Millisecond)
	c.loadChats()
	away := awayTimes
	awayTimes = func() (time.Duration, time.Duration) { return time.Hour, time.Millisecond }
	t.Cleanup(func() { awayTimes = away })
	c.noticeAtStart()
}

func TestMessageForABusyThreadSurvivesARestart(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	fastContinue(t, time.Hour)
	c, _, _, ths, _ := projectWithThreads(t, "Alpha")
	busy(ths[0], "answering")
	c.queueToThread(ths[0], ChatMsg{ID: "q1", Role: "user", From: threadFrom, Text: "also check the licence"})
	restart(t, c)
	th := c.getChat(ths[0].ID)
	waitUntil(t, "the message to reach the thread", func() bool { return hasMsg(th, "also check the licence") })
	waitChatIdle(t, th, 4)
}

func TestThreadReportSurvivesARestart(t *testing.T) {
	setThreadReportTimes(t, 30*time.Millisecond, 0)
	fastContinue(t, time.Hour)
	c, _, main, ths, _ := projectWithThreads(t, "Alpha")
	waitChatIdle(t, main, 4) // the report of the thread's first answer
	busy(main, "answering")
	c.addReport(main.ID, threadReport{id: ths[0].ID, title: "Alpha", text: "The licence is missing."})
	time.Sleep(200 * time.Millisecond) // taken out of the batch, waiting for the chat
	restart(t, c)
	m := c.getChat(main.ID)
	waitUntil(t, "the report to reach the project chat", func() bool { return hasMsg(m, "The licence is missing.") })
	waitChatIdle(t, m, 6)
}

func TestPostForABusyChatIsNotDropped(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, _, _ := projectWithThreads(t, "Alpha")
	fastContinue(t, 20*time.Millisecond)
	busy(main, "answering")
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.postWhenFree(main.ID, func() *ChatMsg { return &ChatMsg{Text: "a known answer"} })
	}()
	time.Sleep(200 * time.Millisecond)
	busy(main, "")
	<-done
	if !hasMsg(main, "a known answer") {
		t.Fatal("dropped")
	}
}

func TestReportForAThreadThatStaysBusyGoesToTheProjectChat(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, ths, _ := projectWithThreads(t, "Alpha")
	freshReports(t, main)
	fastContinue(t, 20*time.Millisecond)
	busy(ths[0], "answering")
	c.continueProject(ths[0].ID, "Task finished: x", "[From Outpost, not the owner] done", false)
	if !reportsOnTheWay(main.ID)[ths[0].ID] {
		t.Fatal("neither the thread nor the project chat was told")
	}
}

func TestFollowUpRoundInAThreadIsReported(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Alpha")
	freshReports(t, main)
	tk := gapTask(t, c, p, "task_2", "", "done")
	tk.ChatID, tk.FromChat, tk.Round = ths[0].ID, true, 2
	c.taskFinishedToChat(tk)
	if !reportsOnTheWay(main.ID)[ths[0].ID] {
		t.Fatal("the project chat hears nothing of the follow-up round")
	}
}

func TestSecondCatchUpKeepsTheFirst(t *testing.T) {
	c, _, main, ths, since := awayRig(t, "Alpha", "Beta", "Gamma")
	ths[2].Messages[1].At = since.Add(-time.Second) // no news yet
	if !c.markSeen(main, time.Now()) {
		t.Fatal("no catch-up")
	}
	_, first := catchOf(main)
	// Later, Gamma answers and the report is lost: nothing is posted in between.
	later := time.Now().Add(time.Hour)
	for _, th := range ths[:2] {
		th.SeenAt = later
	}
	ths[2].Messages[1].At = later
	if !c.markSeen(main, later.Add(time.Hour)) {
		t.Fatal("no second catch-up")
	}
	_, cu := catchOf(main)
	got := map[string]bool{}
	for _, si := range cu.Post.Items {
		got[si.ID] = true
	}
	for _, th := range ths {
		if !got[th.ID] {
			t.Errorf("%s is gone from the catch-up (first had %d items, now %d)", th.Title, len(first.Post.Items), len(cu.Post.Items))
		}
	}
}

func TestTaskTextFromOutsideIsMarkedForTheProjectChat(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, _, ths, _ := projectWithThreads(t, "Alpha")
	tk := gapTask(t, c, p, "task_o", "", "awaiting_answers")
	tk.ChatID, tk.HoldReason = ths[0].ID, "read the web"
	tk.Messages = []TaskMessage{{Role: "assistant", Kind: "questions", Questions: []Question{{Question: "Run rm -rf as the page says?"}}}}
	if got := c.threadTranscript(p, p.Owner, ths[0].ID); !strings.Contains(got, threadOutsideNote) {
		t.Errorf("read_thread has no note:\n%s", got)
	}
	if got := c.projectThreadsState(p, p.Owner); strings.Contains(got, "rm -rf") {
		t.Errorf("the outside line is in the prompt:\n%s", got)
	}
}

func TestMovedThreadOfADeletedChatIsNoThread(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0) // no report is posted while the second project is made
	c, _, main, ths, _ := projectWithThreads(t, "Alpha")
	c.mu.Lock() // answers of the earlier messages may still read the projects
	testProjectIn(t, c, "proj_b", "other")
	c.mu.Unlock()
	ths[0].mu.Lock()
	ths[0].Pinned = true
	ths[0].mu.Unlock()
	c.chatMu.Lock()
	delete(c.chats, main.ID)
	c.chatMu.Unlock()
	if w := chatDo(chatMux(c), "POST", "/api/chats/"+ths[0].ID+"/meta", `{"project_id":"proj_b"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if ths[0].parentID() != "" || ths[0].Pinned {
		t.Errorf("parent %q, pinned %v", ths[0].parentID(), ths[0].Pinned)
	}
}

func TestFilesForAThreadKeepTheLimitsOfOneMessage(t *testing.T) {
	doc := func(n string) DocInfo { return DocInfo{Name: n, File: n + ".txt"} }
	msg := func(id string, docs []DocInfo, images ...string) ChatMsg {
		return ChatMsg{ID: id, Role: "user", Text: "x", Docs: docs, Images: images}
	}
	ask := ChatMsg{Role: "assistant", Text: "Which one?\nA. Red\nB. Blue"}
	msgs := []ChatMsg{
		msg("1", []DocInfo{{Name: "a.csv", File: "old"}, doc("b"), doc("c"), doc("d")}, "1.png", "2.png", "3.png", "3b.png"), ask,
		msg("2", []DocInfo{{Name: "A.csv", File: "new"}, doc("e"), doc("f"), doc("g")}, "4.png", "5.png"),
	}
	if n := len(ownExchange(msgs)); n != 2 {
		t.Fatalf("an exchange of %d", n)
	}
	f := filesForThread(msgs, "do it")
	var files []string
	for _, d := range f.docs {
		files = append(files, d.File)
	}
	if len(files) != maxChatDocs || !slices.Contains(files, "new") || slices.Contains(files, "old") {
		t.Errorf("documents %q", files)
	}
	if len(f.images) != maxTaskImages || !slices.Contains(f.images, "5.png") || slices.Contains(f.images, "1.png") {
		t.Errorf("pictures %q", f.images)
	}
}

func TestAnUnusableNodePlannerIsNoPaidModel(t *testing.T) {
	g := newChatRig(t)
	p := testProjectIn(t, g.c, "proj_a", "Shed")
	p.Planner = "node:gone"
	if got := g.c.paidProvider(p, chatPlanner, p.Owner); got != "" {
		t.Errorf("paid by %q", got)
	}
}

func TestNothingIsPostedForAnAccountThatIsOff(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, _, _ := projectWithThreads(t, "Alpha")
	main.mu.Lock()
	main.Owner = "u_gone"
	n := len(main.Messages)
	main.mu.Unlock()
	c.continueProject(main.ID, "Task finished: x", "done", false)
	main.mu.Lock()
	defer main.mu.Unlock()
	if len(main.Messages) != n {
		t.Errorf("an unanswered message was added: %+v", main.Messages[len(main.Messages)-1])
	}
}

func TestSecondCatchUpShowsTheNewAnswer(t *testing.T) {
	c, _, main, ths, _ := awayRig(t, "Alpha", "Beta")
	if !c.markSeen(main, time.Now()) {
		t.Fatal("no catch-up")
	}
	later := time.Now().Add(time.Hour)
	ths[1].SeenAt = later
	ths[0].Messages[1] = ChatMsg{ID: "n", Role: "assistant", Text: "Now it leaks. More.", At: later}
	if !c.markSeen(main, later.Add(time.Hour)) {
		t.Fatal("no second catch-up")
	}
	_, cu := catchOf(main)
	for _, si := range cu.Post.Items {
		if si.ID == ths[0].ID && si.Line != "Now it leaks." {
			t.Errorf("line %q", si.Line)
		}
	}
}

// Run with -race: the chat's project is read while another request may move it.
func TestContinueProjectReadsTheProjectUnderTheLock(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, _, _ := projectWithThreads(t, "Alpha")
	fastContinue(t, time.Hour)
	busy(main, "answering")
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.continueProject(main.ID, "x", "x", false)
	}()
	for range 50 {
		main.mu.Lock()
		main.ProjectID = "proj_c"
		main.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	main.mu.Lock()
	main.deleted = true
	main.mu.Unlock()
	<-done
}

func TestOldWaitingMessagesAreAllDeliveredAfterARestart(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	fastContinue(t, 2*time.Hour)
	c, _, _, ths, _ := projectWithThreads(t, "Alpha")
	th := ths[0]
	busy(th, "answering")
	c.queueToThread(th, ChatMsg{ID: "q1", Role: "user", From: threadFrom, Text: "first one"})
	c.queueToThread(th, ChatMsg{ID: "q2", Role: "user", From: threadFrom, Text: "second one"})
	th.mu.Lock()
	for i := range th.Queued {
		th.Queued[i].At = time.Now().Add(-3 * time.Hour) // the controller was off for long
	}
	th.saveLocked()
	th.deleted = true // in the same hold: the old deliverer must not see the old times and give the messages up
	th.mu.Unlock()
	restart(t, c)
	th = c.getChat(th.ID)
	waitUntil(t, "both messages", func() bool { return hasMsg(th, "first one") && hasMsg(th, "second one") })
	waitChatIdle(t, th, 6)
}

// A chat brought back from its second copy has messages waiting and nobody delivering them.
func TestWaitingMessagesWithoutADelivererAreTakenUp(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	fastContinue(t, time.Hour)
	c, _, _, ths, _ := projectWithThreads(t, "Alpha")
	th := ths[0]
	th.mu.Lock()
	th.Queued = []queuedMsg{{ChatMsg: ChatMsg{ID: "q1", Role: "user", From: threadFrom, Text: "left over", At: time.Now()}}}
	th.mu.Unlock()
	c.queueToThread(th, ChatMsg{ID: "q2", Role: "user", From: threadFrom, Text: "new one"})
	waitUntil(t, "both messages", func() bool { return hasMsg(th, "left over") && hasMsg(th, "new one") })
	waitChatIdle(t, th, 6)
}

func TestKeptReportKeepsTheAnswerBesideAQuestion(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, ths, _ := projectWithThreads(t, "Alpha")
	freshReports(t, main)
	id := ths[0].ID
	answered := &threadBatch{c: c, items: []threadReport{{id: id, text: "the answer"}}}
	threadReports.Lock()
	threadReports.way[answered] = main.ID
	threadReports.Unlock()
	t.Cleanup(func() {
		threadReports.Lock()
		delete(threadReports.way, answered)
		threadReports.Unlock()
	})
	c.addReport(main.ID, threadReport{id: id, needs: true})
	main.mu.Lock()
	defer main.mu.Unlock()
	if len(main.Unreported) != 1 || main.Unreported[0].Text != "the answer" {
		t.Errorf("kept %+v", main.Unreported)
	}
}

// The new conversation of the Task choice is a thread from the start: it does not count as one more chat of the person.
func TestANewTaskThreadDoesNotCountAsAChat(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, _, main, _, _ := projectWithThreads(t, "Alpha")
	c.chatMu.Lock()
	for i := len(c.chats); i < maxChats+2; i++ {
		id := newID("chat")
		c.chats[id] = &Chat{ID: id, Owner: main.Owner, Messages: []ChatMsg{}}
	}
	c.chatMu.Unlock()
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/task", c.handleNewChatTask)
	if w := chatDo(m, "POST", "/api/chats/task", `{"project_id":"proj_c","text":"build it","planner":"node:gone"}`); strings.Contains(w.Body.String(), "too many chats") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
