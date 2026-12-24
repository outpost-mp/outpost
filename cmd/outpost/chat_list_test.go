package main

import (
	"testing"
	"time"
)

// One chat that is being saved (its lock is held while the disk takes the file) holds up the list, which waits for it,
// but not the other chats.
func TestChatListDoesNotHoldUpOtherChats(t *testing.T) {
	c := &Controller{chats: map[string]*Chat{"a": {ID: "a", Title: "A"}, "b": {ID: "b", Title: "B"}}}
	a := c.chats["a"]
	a.mu.Lock()
	listed := make(chan int, 1)
	go func() { listed <- len(c.chatSummaries(adminID)) }()
	time.Sleep(50 * time.Millisecond) // the list has reached the chat that is being saved
	got := make(chan bool, 1)
	go func() { got <- c.getChat("b") != nil }()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Error("another chat cannot be opened while one is being saved")
	}
	a.mu.Unlock()
	if n := <-listed; n != 2 {
		t.Errorf("%d chats listed, want 2", n)
	}
	a.mu.Lock()
	a.deleted = true
	a.mu.Unlock()
	if n := len(c.chatSummaries(adminID)); n != 1 {
		t.Errorf("%d chats listed after one was deleted, want 1", n)
	}
}
