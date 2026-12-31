package main

import (
	"testing"
)

func TestMessagingSendChoice(t *testing.T) {
	for _, x := range []struct {
		send, event string
		here, want  bool
	}{
		{"", "done", false, false}, {"", "done", true, true}, {"", "plan", false, true}, {"", "question", false, true},
		{"", "failed", false, true}, {"", "node_offline", false, true}, {"", "weekly", false, false}, {"", "digest", false, false},
		{msgSendReplies, "failed", false, false}, {msgSendReplies, "plan", true, true}, {msgSendReplies, "done", true, true},
		{msgSendAll, "done", false, true}, {msgSendAll, "weekly", false, true},
	} {
		if got := msgWanted(x.send, x.event, x.here); got != x.want {
			t.Errorf("msgWanted(%q, %q, %v) = %v", x.send, x.event, x.here, got)
		}
	}
}

func TestMessagingSendChoiceIsSavedAndApplied(t *testing.T) {
	c, s := msgRig(t)
	task := waitingPlan(c, "task_1")
	if w := c.appCall(c.handleMsgSend, adminID, `{"send":"loud"}`); w.Code != 400 {
		t.Fatal("an unknown choice was taken:", w.Code)
	}
	if w := c.appCall(c.handleMsgSend, "uB", `{"send":"all"}`); w.Code != 409 {
		t.Fatal("a person without a link:", w.Code)
	}
	if w := c.appCall(c.handleMsgSend, adminID, `{"send":"replies"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	c.loadMessaging()
	c.msgr.mu.Lock()
	saved := c.msgr.st.Links[0].Send
	c.msgr.mu.Unlock()
	if saved != msgSendReplies {
		t.Fatalf("saved %q", saved)
	}

	before := s.count()
	c.msgAlert(adminID, "failed", "Dice roller", "It broke.", task.ID, "")
	c.msgAlert("", "node_offline", "Node offline", "gpu-box", "", "")
	if n := s.count(); n != before {
		t.Fatalf("only replies, yet %d messages went out", n-before)
	}
	task.mu.Lock()
	task.Via = "telegram"
	task.mu.Unlock()
	c.msgAlert(adminID, "failed", "Dice roller", "It broke.", task.ID, "")
	if n := s.count(); n != before+1 {
		t.Fatalf("a task started on the phone sent %d messages", n-before)
	}
}

func TestMessagingFollowsATaskActedOnThere(t *testing.T) {
	c, s := msgRig(t)
	task := waitingPlan(c, "task_1")
	if w := c.appCall(c.handleMsgSend, adminID, `{"send":"replies"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	c.msgr.mu.Lock()
	link, cl := *c.msgr.st.Links[0], c.msgr.live["telegram"]
	c.msgr.mu.Unlock()
	(&msgSess{c: c, cl: cl, link: link, u: c.currentUser(adminID)}).follow(task)
	before := s.count()
	c.msgAlert(adminID, "failed", "Dice roller", "It broke.", task.ID, "")
	if n := s.count(); n != before+1 {
		t.Fatalf("a task acted on from the phone sent %d messages", n-before)
	}
}
