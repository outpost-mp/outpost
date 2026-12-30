package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// awayRig is a project chat whose threads reported while the owner was away, since an hour ago.
func awayRig(t *testing.T, titles ...string) (*Controller, *Project, *Chat, []*Chat, time.Time) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, titles...)
	since := time.Now().Add(-time.Hour)
	eventually(t, "the threads' first answers are reported", func() bool { return reported(main) == len(ths) }) // one that came later would count as on its way
	threadReports.Lock()
	delete(threadReports.m, main.ID) // of the threads' first answers
	threadReports.Unlock()
	main.mu.Lock()
	main.Messages = []ChatMsg{{ID: "u0", Role: "user", Text: "Do it all", ByHand: true, At: since.Add(-time.Minute)}, {ID: "a0", Role: "assistant", Text: "Started.", At: since.Add(-30 * time.Second)}}
	main.SeenAt = since
	main.mu.Unlock()
	for _, th := range ths {
		th.mu.Lock()
		th.Messages = []ChatMsg{{ID: "q" + th.ID, Role: "user", From: threadFrom, Text: "Look", At: since.Add(-20 * time.Second)}, {ID: "r" + th.ID, Role: "assistant", Text: "All of " + th.Title + " is fine. More.", At: since.Add(time.Minute)}}
		th.mu.Unlock()
	}
	return c, p, main, ths, since
}

// report puts a report about threads in the project chat, with the answer to it.
func report(c *Controller, main *Chat, id string, at time.Time, answer string, ths ...*Chat) {
	var items []threadReport
	for _, th := range ths {
		items = append(items, threadReport{id: th.ID, title: th.Title, text: lastAnswerLocked(th).Text})
	}
	post := c.statusPostFor(main.ID, items)
	main.mu.Lock()
	defer main.mu.Unlock()
	main.Messages = append(main.Messages, ChatMsg{ID: id, Role: "user", Auto: "answered", Status: post, At: at})
	if answer != "" {
		main.Messages = append(main.Messages, ChatMsg{ID: id + "a", Role: "assistant", Text: answer, At: at.Add(time.Second)})
	}
}

func catchOf(main *Chat) (at string, cu *CatchUp) {
	main.mu.Lock()
	defer main.mu.Unlock()
	for _, m := range main.Messages {
		if m.Catch != nil {
			at, cu = m.ID, m.Catch
		}
	}
	return at, cu
}

func TestCatchUpAfterBeingAway(t *testing.T) {
	c, p, main, ths, since := awayRig(t, "Alpha", "Beta", "Gamma", "Delta")
	ths[1].Messages[1].Text = "Which one?\nA. Red\nB. Blue"
	ths[2].Messages[1] = ChatMsg{ID: "x", Role: "assistant", Error: "node gone", At: since.Add(time.Minute)}
	report(c, main, "m1", since.Add(2*time.Minute), "The Alpha review found nothing. The rest is detail.", ths[0])
	report(c, main, "m2", since.Add(3*time.Minute), "Two are back.", ths[1])
	main.Messages = append(main.Messages, ChatMsg{ID: "e", Role: "assistant", Error: "failed here", At: since.Add(4 * time.Minute)})
	// Gamma and Delta answered, but no report of it reached the chat.
	if c.markSeen(main, since.Add(awayAfter-time.Second)) {
		t.Fatal("they were not away")
	}
	main.SeenAt = since
	if !c.markSeen(main, time.Now()) {
		t.Fatal("no catch-up")
	}
	at, cu := catchOf(main)
	if at != "m1" || cu.Below || !slices.Equal(cu.Fold, []string{"m1", "m1a", "m2", "m2a"}) {
		t.Fatalf("at %s, %+v", at, cu)
	}
	got := map[string]StatusItem{}
	for _, si := range cu.Post.Items {
		got[si.Title] = si
	}
	if len(got) != 4 || len(cu.Post.Items) != 4 || got["Alpha"].Line != "The Alpha review found nothing." || got["Beta"].State != "needs" || got["Beta"].Ask == nil ||
		got["Gamma"].State != "failed" || got["Delta"].Line != "All of Delta is fine." || cu.Post.Summary != "One thing needs you." {
		t.Fatalf("%+v", cu.Post)
	}
	if c.markSeen(main, time.Now()) {
		t.Error("twice")
	}
	// the card in it follows the thread, as on every list
	ths[1].Messages = append(ths[1].Messages, ChatMsg{Role: "user", Text: "Red", Card: true, Typed: true, At: time.Now()})
	if page := string(c.chatForPage(main)); strings.Count(page, `"answer":"Red"`) < 2 {
		t.Error("the card in the catch-up is not answered")
	}
	// a second absence sums up only what is new
	then := time.Now()
	main.SeenAt = then
	for _, th := range ths[:2] {
		th.Messages = append(th.Messages, ChatMsg{Role: "user", From: threadFrom, Text: "And?", At: then}, ChatMsg{ID: "n" + th.ID, Role: "assistant", Text: "Done again.", At: then.Add(time.Minute)})
	}
	report(c, main, "m3", then.Add(2*time.Minute), "One.", ths[0])
	report(c, main, "m4", then.Add(3*time.Minute), "Two.", ths[1])
	if !c.markSeen(main, then.Add(time.Hour)) {
		t.Fatal("no second catch-up")
	}
	if at, cu = catchOf(main); at != "m3" || len(cu.Post.Items) != 2 {
		t.Errorf("at %s, %+v", at, cu.Post)
	}
	_ = p
}

func TestCatchUpNeedsSomethingToSumUp(t *testing.T) {
	c, _, main, ths, since := awayRig(t, "Alpha", "Beta")
	ths[1].Messages[1].At = since.Add(-time.Second)
	report(c, main, "m1", since.Add(2*time.Minute), "Fine.", ths[0])
	if c.markSeen(main, time.Now()) {
		t.Error("one update is shown as it is")
	}
	// they wrote meanwhile, so they were here
	main.SeenAt = since
	ths[1].Messages[1].At = since.Add(time.Minute)
	report(c, main, "m2", since.Add(3*time.Minute), "Fine too.", ths[1])
	main.Messages = append(main.Messages, ChatMsg{ID: "u1", Role: "user", Text: "ok", At: since.Add(4 * time.Minute)})
	if c.markSeen(main, time.Now()) {
		t.Error("the owner has read them")
	}
	// the first look ever has no absence before it
	main.SeenAt = time.Time{}
	if c.markSeen(main, time.Now()) || main.SeenAt.IsZero() {
		t.Error("the first look")
	}
}

func TestLongCatchUpKeepsWhatNeedsThem(t *testing.T) {
	p := &StatusPost{}
	for range statusMaxItems + 4 {
		p.Items = append(p.Items, StatusItem{State: "done"})
	}
	p.Items = append(p.Items, StatusItem{State: "needs", ID: "n"}, StatusItem{State: "failed", ID: "f"}, StatusItem{State: "working"})
	p.count()
	if p.Items[2].State != "working" {
		t.Error("work that goes on is cut before finished work")
	}
	if p.More != 7 || p.Items[0].ID != "n" || p.Items[1].ID != "f" || !strings.Contains(p.plainText(), "and 7 more") {
		t.Errorf("%d more, first %+v", p.More, p.Items[0])
	}
}

// Only the owner at the web UI counts as looking.
func TestSeenIsTheOwnersAtThePage(t *testing.T) {
	c, _, main, _, since := awayRig(t, "Alpha")
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/seen", c.handleChatSeen)
	if w := chatDo(m, "POST", "/api/chats/"+main.ID+"/seen", ""); w.Code != 200 || !main.SeenAt.Equal(since) {
		t.Errorf("a request without a session: %d, %v", w.Code, main.SeenAt)
	}
	if w := chatDo(m, "POST", "/api/chats/nope/seen", ""); w.Code != 404 {
		t.Errorf("no such chat: %d", w.Code)
	}
}

func TestQuestionNobodySawIsNotified(t *testing.T) {
	c, p, main, ths, since := awayRig(t, "Alpha", "Beta", "Gamma", "Delta")
	ths[0].Messages[1].Text = "Which one?\nA. Red\nB. Blue"
	ths[1].Messages[1].Text = "Should it be blue?"
	ths[2].Messages[1] = ChatMsg{ID: "x", Role: "assistant", Error: "node gone", At: since.Add(time.Minute)}
	recent := func() []Notification {
		c.nt.mu.Lock()
		defer c.nt.mu.Unlock()
		return append([]Notification(nil), c.nt.recent...)
	}
	report(c, main, "m1", since.Add(3*time.Minute), "", ths[:3]...)
	main.SeenAt = time.Now()
	if c.noticeThreads(main.ID, time.Now()); len(recent()) != 0 {
		t.Fatal("they have seen it")
	}
	main.SeenAt = since.Add(2 * time.Minute) // after the threads stopped, before the project chat said so
	c.noticeThreads(main.ID, time.Now())
	c.noticeThreads(main.ID, time.Now()) // once each
	got := recent()
	if len(got) != 2 || got[0].Event != "question" || !strings.Contains(got[0].Message, "Alpha: Which one?") || !strings.Contains(got[0].Message, "Beta: Should it be blue?") ||
		got[1].Event != "failed" || got[1].Title != "Gamma" {
		t.Fatalf("%+v", got)
	}
	// a question of the owner's own in the thread is not news to them
	ths[3].Messages = append(ths[3].Messages, ChatMsg{Role: "user", Text: "hm", ByHand: true, At: time.Now()}, ChatMsg{ID: "z", Role: "assistant", Text: "What do you mean?", At: time.Now()})
	// a working agent's question has no notification of its own; a planner's has
	for id, kind := range map[string]string{"k1": "agent", "k2": "questions"} {
		tk := gapTask(t, c, p, id, "", map[string]string{"agent": "running", "questions": "awaiting_answers"}[kind])
		tk.mu.Lock()
		tk.ChatID = ths[3].ID
		tk.Messages = []TaskMessage{{ID: "m" + id, Role: "assistant", Kind: kind, Pending: kind == "agent", Time: time.Now(), Questions: []Question{{ID: "q", Question: "Tabs or spaces?"}}}}
		tk.mu.Unlock()
		c.noticeThreads(main.ID, time.Now())
		if n := len(recent()); kind == "agent" && n != 3 || n > 3 {
			t.Fatalf("%s: %+v", kind, recent())
		}
		c.mu.Lock()
		delete(c.tasks, id)
		c.mu.Unlock()
	}
}

// A thread the owner writes in reports nothing to the project chat, but a failure or choices there still stop the work.
func TestOwnThreadThatStopsIsNotified(t *testing.T) {
	c, _, main, ths, since := awayRig(t, "Alpha", "Beta", "Gamma")
	for i, a := range []ChatMsg{{Error: "node gone"}, {Text: "Which one?\nA. Red\nB. Blue"}, {Text: "Anything else?"}} {
		a.ID, a.Role, a.At = "own"+ths[i].ID, "assistant", since.Add(6*time.Minute)
		ths[i].Messages = append(ths[i].Messages, ChatMsg{Role: "user", Text: "go on", ByHand: true, At: since.Add(5 * time.Minute)}, a)
		ths[i].SeenAt = since.Add(5 * time.Minute)
	}
	c.noticeThreads(main.ID, time.Now())
	c.nt.mu.Lock()
	defer c.nt.mu.Unlock()
	if r := c.nt.recent; len(r) != 2 || r[0].Title != "Beta" || r[1].Title != "Alpha" {
		t.Errorf("%+v", r)
	}
}

func TestCatchUpLeavesWhatStandsForItself(t *testing.T) {
	c, _, main, ths, since := awayRig(t, "Alpha", "Beta", "Gamma")
	ths[0].Messages[1].At, ths[1].Messages[1].At = since.Add(-time.Second), since.Add(-time.Second)
	report(c, main, "m1", since.Add(2*time.Minute), "Alpha is fine. Should I start a task to fix the parser now?", ths[0])
	report(c, main, "m2", since.Add(3*time.Minute), "Beta is fine.", ths[1])
	// Gamma's report waits for the busy project chat, or for its batch.
	b := &threadBatch{c: c, items: []threadReport{{id: ths[2].ID}}}
	for _, on := range []bool{true, false} {
		threadReports.Lock()
		if on {
			threadReports.way[b] = main.ID
		} else {
			delete(threadReports.way, b)
		}
		threadReports.Unlock()
		main.mu.Lock()
		main.SeenAt = since
		for i := range main.Messages {
			main.Messages[i].Catch = nil
		}
		main.mu.Unlock()
		if !c.markSeen(main, time.Now()) {
			t.Fatal("no catch-up")
		}
		if _, cu := catchOf(main); !slices.Equal(cu.Fold, []string{"m2", "m2a"}) || len(cu.Post.Items) != map[bool]int{true: 2, false: 3}[on] {
			t.Errorf("on the way %v: fold %q, %+v", on, cu.Fold, cu.Post.Items)
		}
	}
}

func TestSeenAfterTheClockWasAhead(t *testing.T) {
	c, _, main, _, _ := awayRig(t, "Alpha")
	now := time.Now()
	main.SeenAt = now.Add(48 * time.Hour)
	if c.markSeen(main, now) || !main.SeenAt.Equal(now) {
		t.Errorf("%v", main.SeenAt)
	}
	// what they see is saved when something came since the last save, so a restart does not notify it
	main.Updated = now.Add(time.Second)
	c.markSeen(main, now.Add(2*time.Second))
	if !main.seenSaved.Equal(now.Add(2 * time.Second)) {
		t.Errorf("saved %v", main.seenSaved)
	}
}

// The light line about a thread the owner writes in is written again while they go on there; a catch-up under it stays.
func TestCatchUpStaysOnARewrittenLine(t *testing.T) {
	ch := &Chat{}
	ch.addHeardLocked(&ChatMsg{ID: "h1", Heard: &HeardNote{Thread: "t"}})
	ch.Messages[0].Catch = &CatchUp{Below: true, Post: &StatusPost{}}
	ch.addHeardLocked(&ChatMsg{ID: "h2", Heard: &HeardNote{Thread: "t"}})
	if len(ch.Messages) != 1 || ch.Messages[0].Catch == nil {
		t.Errorf("%+v", ch.Messages)
	}
}
