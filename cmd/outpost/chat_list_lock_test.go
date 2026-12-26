package main

import (
	"testing"
	"time"
)

// A chat holds its own lock while it is saved, on a slow disk for seconds. What looks into every chat must not keep the
// list of all of them locked for that long: no other chat could be opened or answered.
func TestSlowChatHoldsUpNoOther(t *testing.T) {
	c := testController(t)
	slow := &Chat{ID: "chat_slow", dir: c.chatsDir(), ProjectID: "p_1", Instructions: "x"}
	other := &Chat{ID: "chat_other", dir: c.chatsDir()}
	c.chatMu.Lock()
	c.chats = map[string]*Chat{slow.ID: slow, other.ID: other}
	c.chatMu.Unlock()
	p := &Project{ID: "p_1", dir: t.TempDir()}
	c.mu.Lock()
	c.projects = map[string]*Project{p.ID: p}
	c.mu.Unlock()
	for name, look := range map[string]func(){
		"threads of a chat":    func() { c.chatHasThreads("chat_none") },
		"threads of a project": func() { c.projectThreads(p, "u_1") },
		"main chat":            func() { c.ensureMainChat(p.ID) },
		"copied instructions":  func() { c.dropCopiedChatInstr("u_1", "old") },
		"tryout prompts":       func() { c.tryoutPrompts("u_1", 3) },
		"chat list":            func() { c.chatSummaries("u_1") },
	} {
		slow.mu.Lock()
		looked, got := make(chan bool), make(chan bool, 1)
		go func() { look(); close(looked) }()
		time.Sleep(30 * time.Millisecond) // it is now waiting for the slow chat
		go func() { got <- c.getChat(other.ID) == other }()
		select {
		case ok := <-got:
			if !ok {
				t.Errorf("%s: the other chat was not found", name)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s: another chat could not be opened while one was being saved", name)
		}
		slow.mu.Unlock()
		<-looked
	}
}
