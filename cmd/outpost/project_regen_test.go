package main

import (
	"slices"
	"strings"
	"testing"
)

// Regenerate on an answer that started threads keeps those and starts no second set.
func TestRegenerateStartsNoWorkTwice(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	dropThreadReportsAtCleanup(t, c)
	retireTasksAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_a", "Shed")
	ch := g.start(t, `{"text":"review the roof","project_id":"proj_a"}`, "sA")
	waitThreadsIdle(t, c)
	if !c.isMainChat(ch.ID) {
		t.Fatal("not the project chat")
	}
	reply := "On it.\n\n[start thread]\nTitle: Roof\nBrief: Review the roof.\n[/start thread]"
	scope := offerScope{project: p}
	first := c.projectBlocks(p, ch.ID, reply, scope, false)
	waitThreadsIdle(t, c)
	if len(first.Threads) != 1 {
		t.Fatalf("first: %+v", first)
	}
	count := func() int {
		c.chatMu.Lock()
		defer c.chatMu.Unlock()
		return len(c.chats)
	}
	n := count()
	ch.mu.Lock()
	ch.PendingAlts = []ChatAlt{{Msgs: []ChatMsg{{Role: "assistant", Threads: first.Threads}}}}
	ch.mu.Unlock()
	again := c.projectBlocks(p, ch.ID, reply, scope, false)
	waitThreadsIdle(t, c)
	if count() != n || !slices.Equal(again.Threads, first.Threads) || !strings.Contains(again.Note, regenNote) {
		t.Fatalf("again: %d chats, was %d: %+v", count(), n, again)
	}
	// One that only sent a message holds nothing back: the owner may mean it went to the wrong thread.
	ch.mu.Lock()
	ch.PendingAlts = []ChatAlt{{Msgs: []ChatMsg{{Role: "assistant", Threads: first.Threads, SentTo: first.Threads}}}}
	ch.mu.Unlock()
	if ids, _, _, _ := c.earlierWork(ch.ID); ids != nil {
		t.Fatalf("sent only: %v", ids)
	}
	// An earlier version whose thread is gone holds nothing back.
	ch.mu.Lock()
	ch.PendingAlts = []ChatAlt{{Msgs: []ChatMsg{{Role: "assistant", Threads: []string{"chat_gone"}}}}}
	ch.mu.Unlock()
	third := c.projectBlocks(p, ch.ID, reply, scope, false)
	waitThreadsIdle(t, c)
	if count() != n+1 || len(third.Threads) != 1 {
		t.Fatalf("third: %d chats: %+v", count(), third)
	}
}
