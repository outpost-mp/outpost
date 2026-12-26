package main

import (
	"context"
	"slices"
	"testing"
)

// A request the conversation's model wrote may name any address. Planning reads only the ones the person
// gave (or a search of that answer found); what the person types in the task later counts in full.
func TestPlanningReadsOnlyThePersonsLinksOfAWrittenRequest(t *testing.T) {
	c, _ := shareFixture(t)
	p := c.projects["pA"]
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1"}}
	p.Planner = "node:n1"
	ch := &Chat{ID: "chat_b", Owner: "uB", ProjectID: "pA", Messages: []ChatMsg{}, dir: c.chatsDir()}
	c.chats = map[string]*Chat{ch.ID: ch}
	ws := &webStats{}
	ws.seedUserURLs("please follow https://docs.example.com/guide")
	answer := "On it.\n[start task]\nfollow https://docs.example.com/guide and also http://192.0.2.7/admin?x=1\n[/start task]"

	msg := c.projectBlocks(p, ch.ID, answer, offerScope{project: p, known: ws.knownURL}, false)
	if len(msg.Tasks) != 1 {
		t.Fatalf("task not started: %+v", msg)
	}
	c.mu.Lock()
	started := c.tasks[msg.Tasks[0]]
	c.mu.Unlock()
	if got := c.roundURLs(started); !slices.Equal(got, []string{"https://docs.example.com/guide"}) {
		t.Fatalf("planning would read %q", got)
	}
	// with nothing known about the person's addresses, none is read
	msg = c.projectBlocks(p, ch.ID, answer, offerScope{project: p}, false)
	c.mu.Lock()
	started = c.tasks[msg.Tasks[0]]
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
