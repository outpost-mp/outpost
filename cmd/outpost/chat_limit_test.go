package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The chat limit is per person and counts what the sidebar shows: another person's chats, archived
// chats and project threads take no room.
func TestChatRoomIsPerPerson(t *testing.T) {
	c := &Controller{chats: map[string]*Chat{}}
	add := func(owner string, n int, archived bool, parent string) {
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("%s-%v-%s-%d", owner, archived, parent, i)
			c.chats[id] = &Chat{ID: id, Owner: owner, Archived: archived, ParentID: parent}
		}
	}
	add("a", maxChats, false, "")
	c.chatMu.Lock()
	defer c.chatMu.Unlock()
	if c.chatRoomLocked("a", false) == nil {
		t.Error("a person at the limit got another chat")
	}
	if err := c.chatRoomLocked("b", false); err != nil {
		t.Errorf("one person's chats blocked another: %v", err)
	}
	if err := c.chatRoomLocked("a", true); err != nil {
		t.Errorf("a project thread was refused at the chat limit: %v", err)
	}
	add("b", maxChats-1, false, "")
	add("b", 300, true, "")
	add("b", 300, false, "parent")
	if err := c.chatRoomLocked("b", false); err != nil {
		t.Errorf("archived chats and threads took room: %v", err)
	}
}

// Two asks at once on one 3D model start one run; the other is told the model is busy.
func TestCadDoubleAskStartsOneRun(t *testing.T) {
	ct := newCadTest(t, "```scad\ncube([10,5,2]);\n```")
	out := ct.call(t, ct.c.handleNewCad, "POST", "/api/cad", "", `{"prompt":"a plate"}`)
	id := out["model"].(map[string]any)["id"].(string)
	ct.wait(t, id)
	release := make(chan struct{})
	ct.c.cad.llmStub = func(ctx context.Context, rec *CadRec, msgs []ChatMessage) (string, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return "```scad\ncube([10,5,2]);\n```", nil
	}
	codes := make([]int, 8)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := httptest.NewRequest("POST", "/api/cad/"+id+"/ask", strings.NewReader(`{"text":"make it wider"}`))
			r.SetPathValue("id", id)
			w := httptest.NewRecorder()
			ct.c.handleCadAsk(w, r)
			codes[i] = w.Code
		}(i)
	}
	wg.Wait()
	close(release)
	started, busy := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusAccepted:
			started++
		case http.StatusConflict:
			busy++
		}
	}
	if started != 1 || busy != len(codes)-1 {
		t.Fatalf("%d asks started and %d were refused (codes %v); want exactly one start", started, busy, codes)
	}
	ct.wait(t, id)
}
