package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStatusAskWords(t *testing.T) {
	all, going, one, stop := "all", "going", "one", "stop"
	for msg, want := range map[string]string{
		"What are the threads doing?":              all,
		"what are my threads working on right now": all,
		"What’s running?":                          all,
		"Hi, what is in progress?":                 all,
		"Status":                                   all,
		"status update please":                     all,
		"Give me a status report":                  all,
		"What's the status of the threads?":        all,
		"Does anything need me?":                   all,
		"Is anything waiting on me?":               all,
		"What needs me?":                           all,
		"Are the tasks done yet?":                  all,
		"How are the threads going?":               all,
		"Show me the threads":                      all,
		"How is it going?":                         going,
		"How's the parser review going?":           one,
		"What is the parser thread working on?":    one,
		"Is the parser thread done yet?":           one,
		"Stop the parser thread.":                  stop,
		"Please cancel the parser thread":          stop,

		"What did the threads find?":                  "",
		"What are the threads doing wrong?":           "",
		"Why is the parser thread still running?":     "",
		"What is the status code for a missing page?": "",
		"Status codes":                                         "",
		"What's running on port 8080?":                         "",
		"Stop the threads from starting tasks":                 "",
		"Stop the parser thread and start over":                "",
		"Stop the server":                                      "",
		"How are the threads in this program started?":         "",
		"Show me the threads that failed and why":              "",
		"What are threads?":                                    "",
		"Is the parser thread safe?":                           "",
		"What are the threads doing? Also review the LICENSE.": "",
		"": "",
	} {
		ask, got := plainAsk(msg), ""
		switch {
		case statusAskRe.MatchString(ask):
			got = all
		case howGoingRe.MatchString(ask):
			got = going
		case oneThreadRe.MatchString(ask):
			got = one
		case stopThreadRe.MatchString(ask):
			got = stop
		}
		if got != want {
			t.Errorf("%q read as %q, want %q", msg, got, want)
		}
	}
}

// None of the messages scored for routing (testing/decision_probe) is mistaken for a question about the threads, except
// those that are one: starting a thread and passing a message on come first.
func TestStatusAskLeavesRoutingAlone(t *testing.T) {
	raw, err := os.ReadFile("../../testing/decision_probe/followups.json")
	if err != nil {
		t.Fatal(err)
	}
	var d followUps
	if err := json.Unmarshal(raw, &d); err != nil || len(d.Cases) < 79 {
		t.Fatal(len(d.Cases), err)
	}
	for _, tc := range d.Cases {
		ask := plainAsk(tc.Msg)
		if statusAskRe.MatchString(ask) || howGoingRe.MatchString(ask) || oneThreadRe.MatchString(ask) || stopThreadRe.MatchString(ask) {
			if tc.Want == "thread" || clearThreadAsk(tc.Msg) {
				t.Errorf("%q (%s) read as a question about the threads", tc.Msg, tc.Want)
			}
			t.Logf("answered with the list: %q", tc.Msg)
		}
	}
}

// The list comes at once while the only node is taken, and the chat model is not asked.
func TestStatusAnsweredWithoutTheModel(t *testing.T) {
	c, p, main, ths, specs := projectWithThreads(t, "Review the parser", "Compare the date libraries")
	waitChatIdle(t, main, 4) // hello, and the report about both threads
	if !c.tryReserve("n") {
		t.Fatal("the node is not free")
	}
	defer c.releaseNode("n")
	ths[0].mu.Lock()
	ths[0].Busy, ths[0].Updated, ths[0].Reading = "answering", time.Now().Add(-3*time.Minute), []string{"Read parser.go"}
	cancelled := make(chan struct{})
	var once sync.Once
	ths[0].cancel = func() { once.Do(func() { close(cancelled) }) }
	ths[0].mu.Unlock()
	ths[1].mu.Lock()
	ths[1].Messages = append(ths[1].Messages, ChatMsg{ID: "m_q", Role: "assistant", Text: "Both work. Shall I pick the smaller one?", Outside: true})
	ths[1].mu.Unlock()
	asked := len(*specs)
	m := chatMux(c)
	send := func(text string, n int) ChatMsg {
		t.Helper()
		if w := chatDo(m, "POST", "/api/chats/"+main.ID+"/messages", `{"text":"`+text+`"}`); w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return lastWhenIdle(t, c, main.ID, n)
	}
	got := send("What are the threads doing?", 6)
	st := got.Status
	if st == nil || len(st.Items) != 2 || st.Summary != "One thing needs you." {
		t.Fatalf("answer %+v status %+v", got, st)
	}
	if a, b := st.Items[0], st.Items[1]; a.State != "needs" || a.Line != "Shall I pick the smaller one?" || b.State != "working" || b.Line != "Answering for 3 minutes. Last: Read parser.go." {
		t.Fatalf("items %+v", st.Items)
	}
	if !strings.Contains(got.Text, "- Review the parser (thread, working): Answering") || !got.Outside {
		t.Fatalf("text %q outside %v", got.Text, got.Outside)
	}
	if got = send("How is the parser review going?", 8); got.Status == nil || len(got.Status.Items) != 1 || got.Status.Items[0].ID != ths[0].ID {
		t.Fatalf("one thread: %+v", got.Status)
	}
	if s := c.projectThreadsState(p, ""); !strings.Contains(s, "now: Answering for 3 minutes. Last: Read parser.go.") {
		t.Fatalf("the model is not told what the thread is at: %s", s)
	}
	if got = send("Stop the parser thread.", 10); !strings.HasPrefix(got.Text, `Stopped the thread "Review the parser"`) {
		t.Fatalf("stop: %q", got.Text)
	}
	select {
	case <-cancelled:
	default:
		t.Fatal("the thread was not stopped")
	}
	if len(*specs) != asked {
		t.Fatal("the chat model was asked")
	}
	ths[0].mu.Lock()
	ths[0].Busy, ths[0].cancel = "", nil
	ths[0].mu.Unlock()
}

// Nothing to list, a thread nobody has, or small talk while nothing works: the chat model answers.
func TestStatusLeftToTheModel(t *testing.T) {
	c := chatController(t)
	p := testProjectIn(t, c, "proj_s", "quiet")
	ch := &Chat{ID: "chat_m", ProjectID: p.ID, dir: c.chatsDir()}
	c.chats[ch.ID] = ch
	try := func(text string) bool {
		ch.Messages = []ChatMsg{{ID: "m1", Role: "user", Text: text}}
		_, ok := c.statusAtOnce(context.Background(), p, ch)
		return ok
	}
	for _, text := range []string{"What are the threads doing?", "Stop the parser thread"} {
		if try(text) {
			t.Errorf("%q answered with no threads", text)
		}
	}
	th := &Chat{ID: "chat_t", ProjectID: p.ID, ParentID: ch.ID, Title: "Review the parser", Updated: time.Now().Add(-48 * time.Hour), dir: c.chatsDir(), Messages: []ChatMsg{{ID: "a", Role: "assistant", Text: "Fine."}}}
	c.chats[th.ID] = th
	if try("What are the threads doing?") {
		t.Error("a thread that finished two days ago was listed")
	}
	if !try("How is the parser review going?") {
		t.Error("a thread asked for by name was not found")
	}
	if try("How is the docs review going?") {
		t.Error("answered about another thread")
	}
	th.Updated = time.Now()
	if !try("What are the threads doing?") || try("How is it going?") {
		t.Error("small talk while nothing works, or a finished thread not listed")
	}
	th.ParentID, ch.ParentID = "x", "x"
	if try("What are the threads doing?") {
		t.Error("a thread answered for the project chat")
	}
}
