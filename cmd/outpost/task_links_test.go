package main

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// A request the conversation's model wrote may name any address. Planning reads only the ones the person
// gave (or a search of that answer found); what the person types in the task later counts in full.
func TestPlanningReadsOnlyThePersonsLinksOfAWrittenRequest(t *testing.T) {
	c, _ := shareFixture(t)
	noWebFor("https://docs.example.com/guide", "https://example.org/two", "http://192.0.2.9/notes", "http://192.0.2.7/admin")
	p := c.projects["pA"]
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	p.Planner = "node:n1"
	ch := &Chat{ID: "chat_b", Owner: "uB", ProjectID: "pA", Messages: []ChatMsg{}, dir: c.chatsDir()}
	c.chats = map[string]*Chat{ch.ID: ch}
	ws := &webStats{}
	ws.seedUserURLs("please follow https://docs.example.com/guide")
	answer := "On it.\n[start task]\nfollow https://docs.example.com/guide and also http://192.0.2.7/admin?x=1\n[/start task]"

	msg := c.projectBlocks(p, ch.ID, answer, offerScope{project: p, known: ws.knownURL}, false)
	if len(msg.Threads) != 1 {
		t.Fatalf("task not started: %+v", msg)
	}
	tid := threadTask(t, c, msg.Threads[0]).ID
	c.mu.Lock()
	started := c.tasks[tid]
	c.mu.Unlock()
	if got := c.roundURLs(started); !slices.Equal(got, []string{"https://docs.example.com/guide"}) {
		t.Fatalf("planning would read %q", got)
	}
	// with nothing known about the person's addresses, none is read
	msg = c.projectBlocks(p, ch.ID, answer, offerScope{project: p}, false)
	tid = threadTask(t, c, msg.Threads[0]).ID
	c.mu.Lock()
	started = c.tasks[tid]
	c.mu.Unlock()
	if got := c.roundURLs(started); len(got) != 0 {
		t.Fatalf("planning would read %q", got)
	}
	// the person's own words in the task
	started.mu.Lock()
	started.addMsgLocked(TaskMessage{Role: "user", Kind: "answers", Text: "see http://192.0.2.9/notes"})
	started.mu.Unlock()
	if got := c.roundURLs(started); !slices.Equal(got, []string{"http://192.0.2.9/notes"}) {
		t.Fatalf("the person's own link: %q", got)
	}
}

// The start_task tool of a chat: the same rule, and a typed /start is the person's own text.
func TestStartTaskToolKeepsOnlyKnownLinks(t *testing.T) {
	c, _ := shareFixture(t)
	noWebFor("https://docs.example.com/guide", "https://example.org/two", "http://192.0.2.9/notes", "http://192.0.2.7/admin")
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	prompt := "read https://docs.example.com/guide then http://192.0.2.7/admin"
	typed, _, err := c.createTask(createReq{Prompt: prompt, Planner: "node:n1"}, nil, createOpts{Owner: "uB"})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.roundURLs(typed); len(got) != 2 {
		t.Fatalf("a typed request keeps its links: %q", got)
	}
	ws := &webStats{}
	ws.seedUserURLs("docs.example.com/guide")
	written, _, err := c.createTask(createReq{Prompt: prompt, Planner: "node:n1"}, nil, createOpts{Owner: "uB", Written: true, Known: ws.knownURL})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.roundURLs(written); !slices.Equal(got, []string{"https://docs.example.com/guide"}) {
		t.Fatalf("planning would read %q", got)
	}
}

// Replying to an earlier answer quotes it in front of the person's message. The addresses in the quote are the
// answer's, not the person's.
func TestQuotedAnswerAddressesAreNotThePersons(t *testing.T) {
	c := chatController(t)
	msgs := []ChatMsg{
		{ID: "m1", Role: "user", Text: "what is new?"},
		{ID: "m2", Role: "assistant", Text: "See http://192.0.2.7/x?note=abc for more.", Outside: true},
		{ID: "m3", Role: "user", Text: "tell me more, and check https://docs.example.com/guide", ReplyTo: "m2"},
	}
	hist := chatHistoryDocs(msgs, nil, nil)
	st := newWebStats(context.Background(), hist)
	st.taint()
	if !c.pageBlocked(context.Background(), st, "http://192.0.2.7/x?note=abc") {
		t.Error("an address of a quoted answer counts as the person's")
	}
	if c.pageBlocked(context.Background(), st, "https://docs.example.com/guide") {
		t.Error("the person's own address is refused")
	}
}

// The planner's questions are its own words: a link in one is not read because the person answered it.
// A request carried into a new round keeps its limit, and a request an MCP client wrote has one.
func TestLinkLimitHoldsThroughAnswersAndNewRounds(t *testing.T) {
	c, _ := shareFixture(t)
	noWebFor("https://docs.example.com/guide", "https://example.org/two", "http://192.0.2.9/notes", "http://192.0.2.7/admin")
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	ws := &webStats{}
	ws.seedUserURLs("https://docs.example.com/guide")
	tk, _, err := c.createTask(createReq{Prompt: "read https://docs.example.com/guide then http://192.0.2.7/admin", Planner: "node:n1"}, nil, createOpts{Owner: "uB", Written: true, Known: ws.knownURL})
	if err != nil {
		t.Fatal(err)
	}
	tk.mu.Lock()
	stop, first := tk.cancel, tk.done // the first planning: retire ends only the newest
	t.Cleanup(func() {
		stop()
		<-first
		tk.retire()
	})
	tk.Status = "awaiting_answers"
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "questions", Questions: []Question{{ID: "q1", Question: "Should I read http://192.0.2.7/admin?x=1 first?"}}})
	tk.mu.Unlock()
	if code, why := c.answerQuestions(tk, map[string][]string{"q1": {"No, use https://example.org/two"}}, "", ""); code != 200 {
		t.Fatal(why)
	}
	if got := c.roundURLs(tk); !slices.Equal(got, []string{"https://docs.example.com/guide", "https://example.org/two"}) {
		t.Fatalf("after the answer planning would read %q", got)
	}
	tk.mu.Lock()
	tk.Round++ // a round of hand edits, then the request is asked again
	tk.addMsgLocked(TaskMessage{Role: "user", Kind: "hand_edit", Text: "Your edits"})
	tk.carryRequestLocked()
	tk.mu.Unlock()
	if got := c.roundURLs(tk); !slices.Equal(got, []string{"https://docs.example.com/guide", "https://example.org/two"}) {
		t.Fatalf("after carrying the request planning would read %q", got)
	}
}

func TestRequestsOverMCPHaveNoLinksRead(t *testing.T) {
	d := newMCPDoor(t)
	d.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	code, b := d.mcpLocal(context.WithValue(t.Context(), userKey{}, d.users[0]), "POST", "/api/tasks", map[string]any{"prompt": "summarise http://192.0.2.7/admin", "planner": "node:n1"})
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var r struct{ ID string }
	json.Unmarshal(b, &r)
	tk := d.getTask(r.ID)
	t.Cleanup(tk.retire)
	if got := d.roundURLs(tk); len(got) != 0 {
		t.Fatalf("planning would read %q", got)
	}
}
