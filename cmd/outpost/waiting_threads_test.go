package main

import "testing"

// The Threads pane marks a thread whose last answer ends with a question; busy and answered ones are not marked.
func TestListChatsMarksWaitingThreads(t *testing.T) {
	c := chatController(t)
	p := testProjectIn(t, c, "proj_w", "w")
	ask := ChatMsg{Role: "assistant", Text: "Which branch should I use?"}
	done := ChatMsg{Role: "assistant", Text: "Done."}
	c.chatMu.Lock()
	c.chats["chat_main"] = &Chat{ID: "chat_main", ProjectID: "proj_w", dir: c.chatsDir()}
	c.chats["chat_ask"] = &Chat{ID: "chat_ask", ProjectID: "proj_w", ParentID: "chat_main", Messages: []ChatMsg{ask}, dir: c.chatsDir()}
	c.chats["chat_done"] = &Chat{ID: "chat_done", ProjectID: "proj_w", ParentID: "chat_main", Messages: []ChatMsg{done}, dir: c.chatsDir()}
	c.chats["chat_busy"] = &Chat{ID: "chat_busy", ProjectID: "proj_w", ParentID: "chat_main", Busy: "answering", Messages: []ChatMsg{ask}, dir: c.chatsDir()}
	c.chatMu.Unlock()
	list := c.chatSummariesArch("", "proj_w", false)
	c.markWaitingThreads(p, "", list)
	got := map[string]bool{}
	for _, m := range list {
		got[m["id"].(string)], _ = m["waiting"].(bool)
	}
	if !got["chat_ask"] || got["chat_done"] || got["chat_busy"] || got["chat_main"] {
		t.Fatalf("waiting marks: %v", got)
	}
}
