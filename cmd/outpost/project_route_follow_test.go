package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type followUps struct {
	Situations map[string]struct{ Title string }
	Cases      []struct {
		In, Want, Msg, Choice string
		Conf                  float64
	}
}

// The rule against the routing model's recorded answers: nothing that belongs elsewhere reaches the thread, and most
// follow-ups that name the review do.
func TestFollowUpNumbers(t *testing.T) {
	raw, err := os.ReadFile("../../testing/decision_probe/followups.json")
	if err != nil {
		t.Fatal(err)
	}
	var d followUps
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	right, wrong, follow, unsure := 0, 0, 0, 0
	for _, tc := range d.Cases {
		kind, about, tells := tellsWork(tc.Msg)
		sent := tells && fitsWork(d.Situations[tc.In].Title, kind, about) && tc.Choice == "thread_1"
		if tc.Want == "thread" {
			follow++
		}
		switch {
		case sent && tc.Want == "thread":
			right++
			if tc.Conf < decideSure {
				unsure++
			}
		case sent:
			wrong++
			t.Errorf("sent to the thread: %q", tc.Msg)
		case tc.Want == "thread":
			t.Logf("left to the chat model (%s, %.0f%%): %q", tc.Choice, 100*tc.Conf, tc.Msg)
		}
	}
	t.Logf("%d of %d follow-ups sent, %d of them with the model less than 80%% sure; %d of %d others sent", right, follow, unsure, wrong, len(d.Cases)-follow)
	if len(d.Cases) < 79 || right < 24 {
		t.Errorf("%d cases, %d follow-ups sent", len(d.Cases), right)
	}
}

// "That review should cover ..." goes to the review when the routing model names the same thread, however sure it is.
// Otherwise the chat model answers, and an answer that sent nothing says so first.
func TestFollowUpNeedsTwoSigns(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Review the parser module", "Speed test")
	ask := "That review should cover the LICENSE file as well."
	main.mu.Lock()
	main.Messages = append(main.Messages, ChatMsg{ID: "m_ask", Role: "user", Text: ask})
	main.mu.Unlock()
	pick := func(pk *routePick) {
		run := &routeRun{started: time.Now(), done: make(chan struct{}), owner: ask, pick: pk}
		close(run.done)
		routeRuns.Store(main.ID, run)
		t.Cleanup(func() { routeRuns.Delete(main.ID) })
	}
	claim := "The LICENSE file was included in that analysis."
	for name, pk := range map[string]*routePick{
		"no pick":        nil,
		"another thread": {choice: "thread", threadID: ths[1].ID, title: "Speed test", conf: 0.6},
		"a new thread":   {choice: routeNewThread, conf: 0.6},
	} {
		pick(pk)
		if got, ok := c.routeAtOnce(t.Context(), p, main); ok {
			t.Errorf("%s: %+v", name, got)
		}
		m := c.projectBlocks(p, main.ID, claim, offerScope{chat: main}, false)
		if !strings.HasPrefix(m.Text, `**Nothing was sent to the thread "Review the parser module".**`) || !strings.HasSuffix(m.Text, claim) {
			t.Errorf("%s: %q", name, m.Text)
		}
	}
	// An answer that did send it has no such line.
	m := c.projectBlocks(p, main.ID, "On it.\n[to thread]\nThread: Speed test\nMessage: hi\n[/to thread]", offerScope{chat: main}, false)
	if m.Text != "On it." || len(m.SentTo) != 1 {
		t.Errorf("sent: %+v", m)
	}
	waitChatIdle(t, ths[1], 4)
	pick(&routePick{choice: "thread", threadID: ths[0].ID, title: "Review the parser module", conf: 0.45})
	got, ok := c.routeAtOnce(t.Context(), p, main)
	if !ok || len(got.SentTo) != 1 || got.SentTo[0] != ths[0].ID {
		t.Fatalf("not sent: %v %+v", ok, got)
	}
	waitChatIdle(t, ths[0], 4)
	ths[0].mu.Lock()
	text := ths[0].Messages[2].Text
	ths[0].mu.Unlock()
	if text != ask {
		t.Errorf("the thread got %q", text)
	}
	// Two reviews: neither is meant for sure. A question is answered without the line.
	ids, err := c.startProjectThreads(p, main.ID, []threadBlock{{title: "Review the README", brief: "Look at it"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	waitChatIdle(t, c.getChat(ids[0]), 2)
	if th := c.meantThread(p, p.Owner, ask); th != nil {
		t.Errorf("two reviews: %q", th.Title)
	}
	if th := c.meantThread(p, p.Owner, "The parser review should cover the LICENSE file."); th != ths[0] {
		t.Errorf("the parser review: %v", th)
	}
	if s := c.notPassedOn(p, main, "What did the speed test find?", &routePick{choice: "thread", title: "Speed test", conf: 0.7}); s != "" {
		t.Errorf("a question: %q", s)
	}
}

// "Yes, start that task now" while the thread works on it has nothing to pass on: no line says that nothing was sent.
func TestGoAheadWhileTheThreadWorks(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Add greet.py")
	th := ths[0]
	pk := &routePick{choice: "thread", threadID: th.ID, title: "Add greet.py", conf: 0.5}
	busy := func(s string) { th.mu.Lock(); th.Busy = s; th.mu.Unlock() }
	defer busy("")
	for _, x := range []struct {
		busy, msg string
		line      bool
	}{
		{"answering", "Yes, start that task now.", false},
		{"answering", "go ahead", false},
		{"answering", "Yes, and use tabs", true},
		{"answering", "Start it with Python 3.8", true},
		{"", "Yes, start that task now.", true}, // it may wait for exactly this
	} {
		busy(x.busy)
		if s := c.notPassedOn(p, main, x.msg, pk); (s != "") != x.line {
			t.Errorf("busy %q, %q: %q", x.busy, x.msg, s)
		}
	}
}
