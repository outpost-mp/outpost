package main

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestClearThreadAsk(t *testing.T) {
	for msg, want := range map[string]bool{
		"Please review the whole parser module and write up how it handles errors, with examples.": true,
		"Review parser.py":                                       true,
		"review cmd/app/main.go for races":                       true,
		"Can you look into how parser.py treats empty lines?":    true,
		"Hi! Could you please investigate slow startups?":        true,
		"Investigate why startup takes so long on Windows":       true,
		"Do a full security audit of the upload route":           true,
		"I'd like you to analyse our error messages":             true,
		"Review this project and say what is missing":            true,
		"OK, now audit the login code":                           true,
		"Can you review the parser?":                             true,
		"Review the API":                                         true,
		"Do a review of the login page":                          true,
		"Investigate the error in parser.py":                     true,
		"Investigate why it failed":                              false,
		"Look into why that happens":                             false,
		"Review the changes it made":                             false,
		"Review what we discussed":                               false,
		"Review the code I pasted":                               false,
		"Please review the PR":                                   false,
		"Investigate the error":                                  false,
		"Look into the failure":                                  false,
		"Review the test results":                                false,
		"Review the output of the last run":                      false,
		"Review all of them":                                     false,
		"Do a review of it":                                      false,
		"Give me an audit of the options":                        false,
		"Can you review PRs?":                                    false,
		"Can you review code?":                                   false,
		"Could you analyze images?":                              false,
		"Will you review every commit from now on?":              false,
		"Would you review the parser if I asked?":                false,
		"Review for parser.py is done":                           false,
		"Review the parser later":                                false,
		"Review the parser only if the tests pass":               false,
		"I want you to audit nothing":                            false,
		"Evaluate the expression (3*4)/2":                        false,
		"Run the audit on the staging data":                      false,
		"Ok thanks":                                              false,
		"What did the review find?":                              false,
		"How did the audit go?":                                  false,
		"Review comments are missing from the page":              false,
		"Audit log is empty":                                     false,
		"Analyze button does nothing":                            false,
		"Review it":                                              false,
		"Please review this":                                     false,
		"Please review that":                                     false,
		"Review the plan":                                        false,
		"Can you review the last answer?":                        false,
		"Please review your answer":                              false,
		"Also review the LICENSE":                                false,
		"Tell the review thread to look into the LICENSE too":    false,
		"Review the parser again":                                false,
		"Review the parser and fix what you find":                false,
		"Review the parser here":                                 false,
		"Briefly assess the parser":                              false,
		"Don't review the parser yet":                            false,
		"Wait before you review the parser":                      false,
		"Why does parse() fail on a line without '='?":           false,
		"Research how other recipe sites scale their quantities": false, // may be a web research run: the model decides
		"": false,
	} {
		if got := clearThreadAsk(msg); got != want {
			t.Errorf("clearThreadAsk(%q) = %v, want %v", msg, got, want)
		}
	}
	for msg, want := range map[string]string{
		"Please review the parser module.":     "Review the parser module",
		"Hi, could you look into slow starts?": "Look into slow starts",
		"i'd like you to audit the login code": "Audit the login code",
	} {
		if got := threadAskTitle(msg); got != want {
			t.Errorf("threadAskTitle(%q) = %q, want %q", msg, got, want)
		}
	}
}

// lastWhenIdle waits until chat id has n messages and is idle, and returns the last.
func lastWhenIdle(t *testing.T, c *Controller, id string, n int) ChatMsg {
	t.Helper()
	ch := c.getChat(id)
	waitChatIdle(t, ch, n)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.Messages[len(ch.Messages)-1]
}

// The request starts its thread while the only node is taken, and the chat model is never asked about it. A message
// that may belong to that thread is left to the chat model when no routing model says where it goes.
func TestClearReviewStartsThreadWithoutTheModel(t *testing.T) {
	c := chatController(t)
	dropThreadReportsAtCleanup(t, c)
	testProjectIn(t, c, "proj_t", "dice")
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	if !c.tryReserve("n") {
		t.Fatal("the node is not free")
	}
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/{id}/regenerate", c.handleChatRegenerate)
	id := newChatID(t, chatDo(m, "POST", "/api/chats", `{"project_id":"proj_t","text":"Please review the parser module."}`))
	ans := lastWhenIdle(t, c, id, 2)
	if len(ans.Threads) != 1 || len(ans.SentTo) != 0 || ans.Error != "" || !strings.Contains(ans.Note, `"here"`) {
		t.Fatalf("answer %+v", ans)
	}
	c.releaseNode("n")
	th := c.getChat(ans.Threads[0])
	waitChatIdle(t, th, 2)
	mu.Lock()
	asked := func(text string) bool { // whether the project chat's model was asked (a thread has another system prompt)
		for _, s := range specs {
			if strings.Contains(s.Messages[0].Content, "This is the project chat") && strings.Contains(s.Messages[len(s.Messages)-1].Content, "User question:\n"+text) {
				return true
			}
		}
		return false
	}
	if asked("Please review") {
		t.Error("the project chat's model was asked too")
	}
	mu.Unlock()
	th.mu.Lock()
	first, title := th.Messages[0], th.Title
	th.mu.Unlock()
	if title != "Review the parser module" || first.Text != "Please review the parser module." || first.From != threadFrom {
		t.Fatalf("thread %q %+v", title, first)
	}
	// Another subject: a second thread. The same subject: the model decides.
	chatDo(m, "POST", "/api/chats/"+id+"/messages", `{"text":"Audit the login route."}`)
	if ans = lastWhenIdle(t, c, id, 4); len(ans.Threads) != 1 || ans.Threads[0] == th.ID {
		t.Fatalf("second request: %+v", ans)
	}
	chatDo(m, "POST", "/api/chats/"+id+"/messages", `{"text":"Review the parser for empty lines."}`)
	lastWhenIdle(t, c, id, 6)
	mu.Lock()
	if !asked("Review the parser for empty lines.") {
		t.Error("a possible follow-up did not go to the model")
	}
	mu.Unlock()
	// Regenerate asks the model.
	chatDo(m, "POST", "/api/chats/"+id+"/messages", `{"text":"Assess the packaging scripts."}`)
	ans = lastWhenIdle(t, c, id, 8)
	if len(ans.Threads) != 1 {
		t.Fatalf("third request: %+v", ans)
	}
	if rec := chatDo(m, "POST", "/api/chats/"+id+"/regenerate", `{"msg_id":"`+ans.ID+`"}`); rec.Code != 200 {
		t.Fatalf("regenerate: %d %s", rec.Code, rec.Body)
	}
	again := lastWhenIdle(t, c, id, 8)
	if again.ID == ans.ID || len(again.Threads) != 0 || again.Text == "" {
		t.Fatalf("Regenerate: %+v", again)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, s := range specs {
		if last := s.Messages[len(s.Messages)-1].Content; strings.Contains(last, "packaging scripts") && strings.Contains(last, "copied as it is") {
			t.Error("Regenerate was told to start the thread again")
		}
	}
}

// With threads on the same subject the routing model's pick decides, when it is sure.
func TestClearReviewFollowsThePick(t *testing.T) {
	c := chatController(t)
	dropThreadReportsAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_t", "dice")
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := chatMux(c)
	id := newChatID(t, chatDo(m, "POST", "/api/chats", `{"project_id":"proj_t","text":"Review the parser module."}`))
	th := lastWhenIdle(t, c, id, 2).Threads[0]
	waitChatIdle(t, c.getChat(th), 2)
	ask := "Review the parser for empty lines."
	ch := c.getChat(id)
	ch.mu.Lock()
	ch.Messages = append(ch.Messages, ChatMsg{ID: "m_ask", Role: "user", Text: ask})
	ch.mu.Unlock()
	pick := func(pk *routePick, owner string) {
		run := &routeRun{started: time.Now(), done: make(chan struct{}), owner: owner, pick: pk}
		close(run.done)
		routeRuns.Store(id, run)
		t.Cleanup(func() { routeRuns.Delete(id) })
	}
	for name, tc := range map[string]struct {
		pick        *routePick
		owner       string
		wantThreads int
	}{
		"not sure":          {&routePick{choice: routeNewThread, conf: 0.6}, ask, 1},
		"answer here":       {&routePick{choice: routeAnswerHere, conf: 0.99}, ask, 1},
		"another message":   {&routePick{choice: routeNewThread, conf: 0.99}, "hello", 1},
		"a thread, unsure":  {&routePick{choice: "thread", threadID: th, conf: 0.85}, ask, 1},
		"a thread now gone": {&routePick{choice: "thread", threadID: "chat_gone", conf: 0.99}, ask, 1},
	} {
		pick(tc.pick, tc.owner)
		if got, ok := c.routeAtOnce(t.Context(), p, ch); ok || len(c.projectThreads(p, p.Owner)) != tc.wantThreads {
			t.Errorf("%s: %+v", name, got)
		}
		if _, left := routeRuns.Load(id); !left {
			t.Errorf("%s: the pick is gone, the chat model's answer still needs it", name)
		}
	}
	pick(&routePick{choice: "thread", threadID: th, conf: 0.95}, ask)
	if got, ok := c.routeAtOnce(t.Context(), p, ch); !ok || len(got.SentTo) != 1 || got.SentTo[0] != th {
		t.Fatalf("not sent to the thread: %v %+v", ok, got)
	}
	waitChatIdle(t, c.getChat(th), 4)
	pick(&routePick{choice: routeNewThread, conf: 0.95}, ask)
	got, ok := c.routeAtOnce(t.Context(), p, ch)
	if !ok || len(got.Threads) != 1 || got.Threads[0] == th {
		t.Fatalf("no new thread: %v %+v", ok, got)
	}
	waitChatIdle(t, c.getChat(got.Threads[0]), 2)
}

// A follow-up that waits for a busy thread is dropped when the thread is deleted: it used to start the deleted thread
// again, which kept a node busy for a project that was gone.
func TestQueuedMessageDoesNotReviveDeletedThread(t *testing.T) {
	c := chatController(t)
	testProjectIn(t, c, "proj_t", "dice")
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	th := &Chat{ID: "chat_th", Owner: adminID, ProjectID: "proj_t", ParentID: "chat_main", Node: "auto", Busy: "answering", dir: c.chatsDir()}
	c.chatMu.Lock()
	c.chats[th.ID] = th
	c.chatMu.Unlock()
	c.queueToThread(th, ChatMsg{ID: "m1", Role: "user", Text: "one more thing", From: threadFrom})
	c.removeProjectChats("proj_t")
	th.mu.Lock()
	th.Busy = "" // its cancelled answer has ended
	th.mu.Unlock()
	time.Sleep(3500 * time.Millisecond) // queueToThread looks again after 3 s
	th.mu.Lock()
	n, busy := len(th.Messages), th.Busy
	c.beginAnswerLocked(th, nil, 0) // whatever else still holds the chat
	mu.Lock()
	calls := len(specs)
	mu.Unlock()
	if n != 0 || busy != "" || calls != 0 {
		t.Fatalf("the deleted thread went on: %d messages, busy %q, %d calls", n, busy, calls)
	}
	th.mu.Lock()
	defer th.mu.Unlock()
	if th.Busy != "" {
		t.Fatal("a deleted chat was answered")
	}
}

func TestTellAsk(t *testing.T) {
	for msg, want := range map[string][2]string{
		"Tell the review thread to also check the LICENSE file.":                 {"the review thread", "Please also check the LICENSE file."},
		"Please ask the README thread to look at the links too":                  {"the README thread", "Please look at the links too."},
		"Can you tell my thread to please test parser.py with empty lines?":      {"my thread", "Please test parser.py with empty lines."},
		"Tell the review thread to check that too":                               {},
		"Tell the review thread to do what you said":                             {},
		"Tell the review thread to stop":                                         {},
		"Tell the review thread to check the LICENSE and start a task for fixes": {},
		"Tell the review thread to check the LICENSE. Then start on the docs.":   {},
		"Tell the review thread to check the LICENSE and tell me the result":     {},
		"Tell the review thread to look at the tests tomorrow":                   {},
		"Ask the review thread what it found":                                    {},
		"What did you tell the review thread to check?":                          {},
		"Don't tell the review thread to check the LICENSE":                      {},
		"Tell me about the review thread":                                        {},
	} {
		ref, text, ok := tellAsk(msg)
		if ref != want[0] || text != want[1] || ok != (want[0] != "") {
			t.Errorf("tellAsk(%q) = %q, %q, %v", msg, ref, text, ok)
		}
	}
}

// "Tell the review thread to ..." reaches the thread it names without the chat model; a name that fits no thread, or
// two, is left to the model.
func TestTellThreadWithoutTheModel(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Review the parser module", "Speed test")
	m := chatMux(c)
	say := func(text string) ChatMsg {
		t.Helper()
		main.mu.Lock()
		n := len(main.Messages)
		main.mu.Unlock()
		chatDo(m, "POST", "/api/chats/"+main.ID+"/messages", `{"text":"`+text+`"}`)
		return lastWhenIdle(t, c, main.ID, n+2)
	}
	ans := say("Tell the review thread to also check the LICENSE file.")
	if len(ans.SentTo) != 1 || ans.SentTo[0] != ths[0].ID || ans.Model != "" || ans.Error != "" || ans.Text != "Sent your message to the thread:" {
		t.Fatalf("answer %+v", ans)
	}
	waitChatIdle(t, ths[0], 4)
	ths[0].mu.Lock()
	got := ths[0].Messages[2]
	ths[0].mu.Unlock()
	if got.Coord != "Please also check the LICENSE file." || len(got.Fwd) != 1 || got.Fwd[0].Text != "Tell the review thread to also check the LICENSE file." || got.From != threadFrom {
		t.Fatalf("the thread got %+v", got)
	}
	for _, text := range []string{"Tell the docs thread to also check the LICENSE file.", "Tell the thread to also check the LICENSE file."} {
		if ans := say(text); len(ans.SentTo) != 0 || ans.Text == "Sent your message to the thread:" {
			t.Errorf("%s: %+v", text, ans)
		}
	}
	if n := len(c.projectThreads(p, p.Owner)); n != 2 {
		t.Errorf("%d threads", n)
	}
}
