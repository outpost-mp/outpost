package main

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// busyChat is a chat of the admin's whose answer is still being written; the link of the test rig waits for it.
func busyChat(c *Controller, id string) *Chat {
	ch := &Chat{ID: id, Owner: adminID, Busy: "writing"}
	c.chatMu.Lock()
	c.chats[id] = ch
	c.chatMu.Unlock()
	c.msgr.mu.Lock()
	l := c.msgr.st.Links[0]
	l.Chat, l.Wait = id, id
	link := *l
	c.msgr.mu.Unlock()
	c.msgAwait(link, true)
	return ch
}

func finishChat(ch *Chat, text string) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	ch.Messages = append(ch.Messages, ChatMsg{ID: "a-" + ch.ID, Role: "assistant", Text: text})
	ch.Busy = ""
}

// /new keeps the answer on its way, also when the next message starts another chat before it is written.
func TestMessagingNewKeepsTheAnswerOnItsWay(t *testing.T) {
	c, s := msgRig(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	old := busyChat(c, "chat_old")
	s.text(77, "/new")
	s.wait(0, "starts a new chat")
	s.text(77, "something else")
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) && s.count() < 2 {
		time.Sleep(5 * time.Millisecond)
	}
	finishChat(old, "the answer to the earlier question")
	s.wait(0, "the answer to the earlier question")
}

// A new connection that lists the open waits just before one of them ends does not send that answer again.
func TestMessagingReconnectDoesNotRepeatAnAnswer(t *testing.T) {
	c, s := msgRig(t)
	ch := busyChat(c, "chat_x")
	c.msgr.mu.Lock()
	listed := *c.msgr.st.Links[0] // as msgResume copies it
	c.msgr.mu.Unlock()
	finishChat(ch, "the one answer")
	s.wait(0, "the one answer")
	k := "chat\n" + listed.key() + "\n" + listed.Wait
	idle := func() bool {
		c.msgr.mu.Lock()
		defer c.msgr.mu.Unlock()
		return c.msgr.st.Links[0].Wait == "" && c.msgr.busy[k] == 0
	}
	for end := time.Now().Add(5 * time.Second); !idle(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the wait did not end")
		}
	}
	c.msgAwait(listed, false)
	for end := time.Now().Add(5 * time.Second); !idle(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the second wait did not end")
		}
	}
	if n := s.count(); n != 1 {
		t.Fatalf("the answer was sent %d times", n)
	}
}

// After /new, /stop still reaches the answer being written.
func TestMessagingStopAfterNew(t *testing.T) {
	c, s := msgRig(t)
	busyChat(c, "chat_old")
	s.text(77, "/new")
	s.wait(0, "starts a new chat")
	n := s.count()
	s.text(77, "/stop")
	s.wait(n, "Stopping the answer.")
}

// An alert the app wanted later is sent without waiting for the next connection (Discord has one for days).
func TestMessagingSendsAHeldBackAlertByItself(t *testing.T) {
	was := msgLateRetry
	msgLateRetry = 20 * time.Millisecond
	t.Cleanup(func() { msgLateRetry = was })
	c, s := dcRig(t, nil)
	s.connected(1)
	time.Sleep(200 * time.Millisecond) // what waited for this connection has been sent
	refused := 0                       // the client itself tries once more
	s.mu.Lock()
	s.refuse = func(method, path string, _ map[string]any) (int, map[string]any) {
		if method == "POST" && path == "/channels/977/messages" && refused < 2 {
			refused++
			return 429, map[string]any{"message": "slow down"}
		}
		return 0, nil
	}
	s.mu.Unlock()
	c.msgSendAlert(msgLate{link: *c.msgr.st.Links[0], event: "node_offline", title: "Node offline", text: "gpu-box", at: time.Now()}, false)
	s.mu.Lock()
	hit := refused == 2
	s.mu.Unlock()
	if !hit {
		t.Fatal("the alert was not refused at all")
	}
	s.wait(0, "gpu-box")
}

// An answer the app wanted later is not counted as sent.
func TestMessagingKeepsAnAnswerThatWasNotTaken(t *testing.T) {
	c, s := msgRig(t)
	s.mu.Lock()
	s.fail["sendMessage"], s.fail["sendDocument"] = 429, 429
	s.mu.Unlock()
	link := *c.msgr.st.Links[0]
	c.msgr.mu.Lock()
	cl := c.msgr.live["telegram"]
	c.msgr.mu.Unlock()
	sess := &msgSess{c: c, cl: cl, link: link, u: c.currentUser(adminID)}
	for _, text := range []string{"short", strings.Repeat("long ", 20000)} {
		if err := sess.sendAnswer("chat_x", ChatMsg{Text: text}); !errors.Is(err, errMsgSlow) {
			t.Errorf("an answer of %d characters: %v", len(text), err)
		}
	}
}

// Where Outpost was in one Discord chat says nothing about another: a chat keeps its own place.
func TestDiscordReadsAChatFromWhereItWasLeft(t *testing.T) {
	c, s := dcRig(t, func(c *Controller, s *dcStub) {
		handled := s.message("77", "before", 3*time.Hour)
		missed := s.message("77", "/help", time.Second)
		s.history = []map[string]any{handled, missed}
		other := s.message("88", "another person's, handled since", 0)
		c.msgr.st.Links[0].Read = dcSeq(handled["id"].(string))
		c.msgr.st.Bots["discord"].Next, c.msgr.st.Bots["discord"].NextAt = dcSeq(other["id"].(string))+1, time.Now()
	})
	s.wait(0, "to chat with your models")
	s.until("the place to be saved", func() bool {
		c.msgr.mu.Lock()
		defer c.msgr.mu.Unlock()
		return c.msgr.st.Links[0].Read == dcSeq(s.history[1]["id"].(string))
	})
}

// A live message of a chat that is still being read does not move the chat's place past what was not read yet.
func TestDiscordLiveMessageWaitsForTheUnreadOnes(t *testing.T) {
	var got []msgIn
	box := &dcInbox{got: func(in msgIn) { got = append(got, in) }, seen: map[int64]bool{}, unread: map[string]int64{"977": 10}}
	box.take(t.Context(), msgIn{Seq: 30, To: "977"}, false)
	box.take(t.Context(), msgIn{Seq: 20, To: "977"}, true)
	box.take(t.Context(), msgIn{Seq: 30, To: "977"}, true)
	if len(got) != 3 || got[0].Own != 0 || got[1].Own != 20 || got[2].Own != 30 || !got[2].Seen {
		t.Fatalf("%+v", got)
	}
}

// What was handled ahead of unread messages is not run again after a restart.
func TestDiscordDoesNotRunAgainWhatItHandledAhead(t *testing.T) {
	c, s := dcRig(t, func(c *Controller, s *dcStub) {
		handled := s.message("77", "before", 3*time.Hour)
		missed := s.message("77", "/help", time.Second)
		ahead := s.message("77", "/status", 0)
		s.history = []map[string]any{handled, missed, ahead}
		c.msgr.st.Links[0].Read = dcSeq(handled["id"].(string))
		c.msgr.st.Links[0].Ahead = []int64{dcSeq(ahead["id"].(string))}
		c.msgr.st.Bots["discord"].Next, c.msgr.st.Bots["discord"].NextAt = dcSeq(ahead["id"].(string))+1, time.Now()
	})
	s.wait(0, "to chat with your models")
	s.until("the place to pass it", func() bool {
		c.msgr.mu.Lock()
		defer c.msgr.mu.Unlock()
		l := c.msgr.st.Links[0]
		return l.Read == dcSeq(s.history[2]["id"].(string)) && len(l.Ahead) == 0
	})
	if n := s.count(); n != 1 {
		t.Fatalf("%d messages: %v", n, s.sent)
	}
}

// An alert of which the first part arrived is not sent again from its start.
func TestMessagingDoesNotRepeatTheStartOfAnAlert(t *testing.T) {
	wasLate, wasSlow := msgLateRetry, msgSlowWait
	msgLateRetry, msgSlowWait = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() { msgLateRetry, msgSlowWait = wasLate, wasSlow })
	c, s := dcRig(t, nil)
	s.connected(1)
	time.Sleep(200 * time.Millisecond)
	posts := 0
	s.mu.Lock()
	s.refuse = func(method, path string, _ map[string]any) (int, map[string]any) {
		if method == "POST" && path == "/channels/977/messages" {
			if posts++; posts > 1 && posts < 14 { // the client and msgSend both try again
				return 429, map[string]any{"message": "slow down"}
			}
		}
		return 0, nil
	}
	s.mu.Unlock()
	c.msgSendAlert(msgLate{link: *c.msgr.st.Links[0], event: "node_offline", title: "Node offline", text: strings.Repeat("first words. ", 400), at: time.Now()}, false)
	s.wait(0, "cut off")
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.sent {
		if x, _ := m["content"].(string); strings.Contains(x, "Node offline") && !strings.Contains(x, "cut off") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the start arrived %d times", n)
	}
}
