package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A chat saved while its answer was on the way gets a line saying the
// controller restarted; a chat at rest is left as it was.
func TestLoadChatsNotesCutOffAnswer(t *testing.T) {
	c := chatController(t)
	if err := os.MkdirAll(c.chatsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(ch *Chat) {
		b, _ := json.Marshal(ch)
		if err := os.WriteFile(filepath.Join(c.chatsDir(), ch.ID+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	q := ChatMsg{ID: "m1", Role: "user", Text: "hello", At: time.Now()}
	write(&Chat{ID: "c_cut", Busy: "answering", Messages: []ChatMsg{q}})
	write(&Chat{ID: "c_rest", Messages: []ChatMsg{q, {ID: "m2", Role: "assistant", Text: "hi"}}})
	write(&Chat{ID: "c_done", Busy: "answering", Messages: []ChatMsg{q, {ID: "m2", Role: "assistant", Text: "hi"}}})
	c.loadChats()
	cut := c.getChat("c_cut")
	if cut == nil || len(cut.Messages) != 2 || cut.Messages[1].Role != "assistant" || cut.Messages[1].Error != chatRestartNote || cut.Busy != "" {
		t.Fatalf("cut-off chat: %+v", cut)
	}
	for _, id := range []string{"c_rest", "c_done"} {
		if ch := c.getChat(id); ch == nil || len(ch.Messages) != 2 || ch.Messages[1].Error != "" {
			t.Fatalf("%s changed: %+v", id, ch)
		}
	}
}

// The earlier versions of an answer that was being written again come back whoever wrote the message before it.
func TestRestartKeepsAReportThatWasWrittenAgain(t *testing.T) {
	c := chatController(t)
	os.MkdirAll(c.chatsDir(), 0o700)
	b, _ := json.Marshal(&Chat{ID: "c1", Busy: "waiting", Messages: []ChatMsg{{ID: "a", Role: "user", Text: "q"}, {ID: "b", Role: "assistant", Text: "Starting research."}},
		PendingAlts: []ChatAlt{{Msgs: []ChatMsg{{ID: "r", Role: "assistant", Text: "the report"}}}}, PendingVer: 1})
	os.WriteFile(filepath.Join(c.chatsDir(), "c1.json"), b, 0o600)
	c.loadChats()
	ch := c.getChat("c1")
	if len(ch.Messages) != 3 || ch.Messages[2].Error != chatRestartNote || len(ch.Messages[2].Alts) != 1 || ch.Messages[2].Alts[0].Msgs[0].Text != "the report" {
		t.Errorf("after the restart: %+v", ch.Messages)
	}
}
