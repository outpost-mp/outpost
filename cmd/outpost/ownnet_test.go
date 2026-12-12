package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The setting's three values, the chat's own switch, and what a task's command gets on a node
// that can close the network and on one that cannot.
func TestOwnNetModesAndChatSwitch(t *testing.T) {
	old := chatWait
	chatWait = 50 * time.Millisecond
	defer func() { chatWait = old }()
	c := chatController(t)
	c.conns["n"] = &nodeConn{}
	c.nodes["n"].Hello = &Hello{NetLock: "ok"}
	c.chatRoutes(http.NewServeMux())
	m := mux2(c)
	m.HandleFunc("POST /api/chats/{id}/netopen", c.handleChatNetOpen)
	do := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return rec
	}
	newChat := func(body string) *Chat {
		rec := do("/api/chats", body)
		var out struct {
			ID string `json:"id"`
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		ch := c.getChat(out.ID)
		if ch == nil {
			t.Fatalf("no chat: %d %s", rec.Code, rec.Body)
		}
		for i := 0; i < 200; i++ {
			ch.mu.Lock()
			busy := ch.Busy
			ch.mu.Unlock()
			if busy == "" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		return ch
	}
	if c.ownNetMode() != ownNetChat {
		t.Fatalf("default mode = %s, want chat", c.ownNetMode())
	}
	ch := newChat(`{"text":"hi","node":"n"}`)
	if !c.codeNetBlocked(ch.ID) || !c.codeNetBlocked("") || c.chatNetOpen(ch) {
		t.Fatal("a new chat, and a task without a chat, start blocked")
	}
	if rec := do("/api/chats/"+ch.ID+"/netopen", `{"open":true}`); rec.Code != 200 {
		t.Fatalf("open: %d %s", rec.Code, rec.Body)
	}
	other := newChat(`{"text":"hi","node":"n"}`)
	if c.codeNetBlocked(ch.ID) || !c.chatNetOpen(ch) || !c.codeNetBlocked(other.ID) {
		t.Fatal("opening one chat opens that chat only")
	}
	if c.ownNetMode() != ownNetChat {
		t.Fatal("a chat's switch changed the cluster's setting")
	}
	if pre := newChat(`{"text":"hi","node":"n","net_open":true}`); !c.chatNetOpen(pre) {
		t.Fatal("a chat created open is open")
	}

	// What a command gets.
	run, fetch, install := []string{"sh", "-c", "python3 main.py"}, []string{"sh", "-c", "curl https://example.com"}, []string{"sh", "-c", "pip install requests"}
	blocked, free := withCodeNet(context.Background(), true), withCodeNet(context.Background(), false)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		argv []string
		want string
	}{
		{"blocked run", blocked, run, "deny"}, {"blocked fetch", blocked, fetch, "deny"}, {"blocked install", blocked, install, "allow"},
		{"free run", free, run, ""}, {"free fetch", free, fetch, "allow"}, {"no mark", context.Background(), run, ""},
	} {
		if got := c.execNetworkFor(tc.ctx, "n", tc.argv); got != tc.want {
			t.Errorf("%s: network %q, want %q", tc.name, got, tc.want)
		}
	}
	c.nodes["n"].Hello.NetLock = "Linux kernel older than 6.7"
	if got := c.execNetworkFor(blocked, "n", run); got != "" {
		t.Errorf("a node that cannot close the network runs the command as before, got %q", got)
	}
	if online, cant := c.netUnlockedLocked(); online != 1 || len(cant) != 1 || cant[0].Why != "Linux kernel older than 6.7" {
		t.Errorf("unlocked nodes = %d %v", online, cant)
	}

	// On: every chat blocked, no switch. Off: nothing blocked, and an open chat does not open Run code.
	c.settings.OwnNet = ownNetOn
	if !c.codeNetBlocked(ch.ID) || c.chatNetOpen(ch) {
		t.Fatal("On blocks every chat")
	}
	if rec := do("/api/chats/"+ch.ID+"/netopen", `{"open":true}`); rec.Code != 409 {
		t.Fatalf("the chat switch outside Per chat: %d", rec.Code)
	}
	c.settings.OwnNet = ownNetOff
	if c.codeNetBlocked(other.ID) || c.chatNetOpen(ch) {
		t.Fatal("Off blocks nothing and gives Run code no network")
	}
	if s := c.nodeSettingsLocked(c.nodes["n"]); s.EngineNetLock {
		t.Fatal("Off must not lock model programs")
	}
	c.settings.OwnNet = ""
	if s := c.nodeSettingsLocked(c.nodes["n"]); !s.EngineNetLock {
		t.Fatal("the default locks model programs")
	}
}
