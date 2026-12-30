package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A project's card counts its threads as the Threads pane does: one that ended on a question needs the owner, one that
// only answered is idle, the project chat itself is not one.
func TestProjectCardCountsThreads(t *testing.T) {
	c := chatController(t)
	c.projects = map[string]*Project{}
	w := httptest.NewRecorder()
	c.handleCreateProject(w, httptest.NewRequest("POST", "/api/projects", strings.NewReader(`{"name":"counted"}`)))
	var p *Project
	for _, x := range c.projects {
		p = x
	}
	if p == nil {
		t.Fatal(w.Body.String())
	}
	main := "chat_main"
	p.ConvChatID = main
	c.chats[main] = &Chat{ID: main, ProjectID: p.ID, Owner: p.Owner}
	view := func() projectView {
		for _, v := range c.projectViews(p.Owner) {
			if v.ID == p.ID {
				return v
			}
		}
		t.Fatal("no view")
		return projectView{}
	}
	if v := view(); v.Threads != nil {
		t.Fatalf("a project with only its project chat has no threads: %+v", v.Threads)
	}
	add := func(id, answer string, resolved bool) {
		c.chatMu.Lock()
		c.chats[id] = &Chat{ID: id, ProjectID: p.ID, ParentID: main, Owner: p.Owner, Resolved: resolved, Updated: time.Now(),
			Messages: []ChatMsg{{Role: "assistant", Text: answer, At: time.Now()}}}
		c.chatMu.Unlock()
	}
	add("asks", "Which store should the notes use?", false)
	add("told", "The README has no install section.", false)
	add("put-away", "Which one?", true)
	n := view().Threads
	if n == nil || n.Waiting != 1 || n.Idle != 1 || n.Resolved != 1 || n.Working != 0 || len(n.IDs) != 3 {
		t.Fatalf("counts: %+v", n)
	}
	// The same bytes each time, or every open page is sent the whole list again each second.
	first := string(mustJSON(t, view().Threads))
	for range 20 {
		if got := string(mustJSON(t, view().Threads)); got != first {
			t.Fatalf("changed by itself: %s then %s", first, got)
		}
	}
}
