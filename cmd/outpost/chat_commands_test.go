package main

import (
	"net/http/httptest"
	"testing"
)

// The text of a task that read web pages stays in the chat after /task and /files, so its mark does too. The mark of an
// older message does not spread to a command that read nothing from outside.
func TestCommandResultsKeepTheOutsideMark(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{
		"t_web":  {ID: "t_web", Owner: "admin", Title: "x", HoldReason: "the planner read web pages", dir: t.TempDir()},
		"t_mine": {ID: "t_mine", Owner: "admin", Title: "y", dir: t.TempDir()},
	}
	ch := &Chat{ID: "chat_a", Owner: "admin", dir: t.TempDir()}
	c.chats[ch.ID] = ch
	for _, x := range []struct {
		cmd     string
		outside bool
	}{{"/task t_mine", false}, {"/task t_web", true}, {"/files t_web", true}, {"/files t_mine", false}, {"/status", false}} {
		if !c.appendCommand(httptest.NewRequest("POST", "/api/chats/chat_a/command", nil), ch, x.cmd) {
			t.Fatal("busy")
		}
		if m := ch.msgCopy(len(ch.Messages) - 1); m.Outside != x.outside || m.Cmd == "" {
			t.Errorf("%s: outside %v, want %v (%s)", x.cmd, m.Outside, x.outside, m.Text)
		}
	}
}
