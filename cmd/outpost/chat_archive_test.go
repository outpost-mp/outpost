package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestArchiveChats(t *testing.T) {
	c := chatController(t)
	testProjectIn(t, c, "proj_a", "a")
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/archive-older", c.handleArchiveOlder)
	old := newChatID(t, chatDo(m, "POST", "/api/chats", `{"text":"old one"}`))
	fresh := newChatID(t, chatDo(m, "POST", "/api/chats", `{"text":"fresh one"}`))
	inProj := newChatID(t, chatDo(m, "POST", "/api/chats", `{"text":"in project","project_id":"proj_a"}`))
	for _, id := range []string{old, fresh, inProj} {
		waitChatIdle(t, c.getChat(id), 2)
	}
	ids := func(q string) string {
		var list []map[string]any
		json.Unmarshal(chatDo(m, "GET", "/api/chats"+q, "").Body.Bytes(), &list)
		var out []string
		for _, e := range list {
			out = append(out, e["id"].(string))
		}
		return strings.Join(out, ",")
	}
	// A chat in a project cannot be archived.
	if rec := chatDo(m, "POST", "/api/chats/"+inProj+"/meta", `{"archived":true}`); rec.Code != 400 {
		t.Fatalf("archived a project conversation: %d", rec.Code)
	}
	// Archive hides it from the sidebar list; the archived list shows it.
	if rec := chatDo(m, "POST", "/api/chats/"+old+"/meta", `{"archived":true}`); rec.Code != 200 {
		t.Fatalf("archive: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(ids(""), old) || !strings.Contains(ids(""), fresh) {
		t.Fatalf("active list %q", ids(""))
	}
	if ids("?archived=1") != old || len(c.chatSummaries(adminID)) != 1 {
		t.Fatalf("archived list %q, sidebar %v", ids("?archived=1"), c.chatSummaries(adminID))
	}
	// Unarchive brings it back.
	chatDo(m, "POST", "/api/chats/"+old+"/meta", `{"archived":false}`)
	if !strings.Contains(ids(""), old) || ids("?archived=1") != "" {
		t.Fatalf("after unarchive %q / %q", ids(""), ids("?archived=1"))
	}
	// Archive chats older than N days: only plain chats with no recent message.
	c.getChat(old).mu.Lock()
	c.getChat(old).Updated = time.Now().Add(-40 * 24 * time.Hour)
	c.getChat(old).mu.Unlock()
	c.getChat(inProj).mu.Lock()
	c.getChat(inProj).Updated = time.Now().Add(-40 * 24 * time.Hour)
	c.getChat(inProj).mu.Unlock()
	if rec := chatDo(m, "POST", "/api/chats/archive-older", `{"days":0}`); rec.Code != 400 {
		t.Fatalf("0 days accepted: %d", rec.Code)
	}
	rec := chatDo(m, "POST", "/api/chats/archive-older", `{"days":30}`)
	var out struct{ Archived int }
	json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || out.Archived != 1 || ids("?archived=1") != old || c.getChat(inProj).Archived {
		t.Fatalf("archive older: %d %s; archived list %q", rec.Code, rec.Body, ids("?archived=1"))
	}
	// A new message brings an archived chat back.
	if rec := chatDo(m, "POST", "/api/chats/"+old+"/messages", `{"text":"still here"}`); rec.Code != 200 {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	waitChatIdle(t, c.getChat(old), 4)
	if c.getChat(old).Archived || !strings.Contains(ids(""), old) {
		t.Fatal("a message did not bring the archived chat back")
	}
}
