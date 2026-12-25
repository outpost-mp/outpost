package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Who may ask the advisor about which answer.
func TestWhichAnswersGetASecondOpinion(t *testing.T) {
	const paid = "claude:" + defaultClaudeModel
	note := ChatMsg{ID: "a1", Role: "assistant", Text: "from my files", Model: "m", Sources: []StashSource{{}}}
	for name, tc := range map[string]struct {
		advisor string
		id      string
		change  func(ch *Chat)
		code    int
		says    string
	}{
		"an answer":                        {"model:big-one", "a1", func(*Chat) {}, 200, ""},
		"the person's own message":         {"model:big-one", "u1", func(*Chat) {}, 404, "answer"},
		"a message that is gone":           {"model:big-one", "nope", func(*Chat) {}, 404, "answer"},
		"an answer without text":           {"model:big-one", "a1", func(ch *Chat) { ch.Messages[1].Text = "" }, 409, "no text"},
		"an answer that was cut off":       {"model:big-one", "a1", func(ch *Chat) { ch.Messages[1].Text, ch.Messages[1].Partial = "", "half an ans" }, 200, ""},
		"from Artifacts, to a local model": {"model:big-one", "a1", func(ch *Chat) { ch.Messages[1] = note }, 200, ""},
		"from Artifacts, to a paid model":  {paid, "a1", func(ch *Chat) { ch.Messages[1] = note }, 409, errAdvisorHeld.Error()},
		"Artifacts in an earlier answer, paid": {paid, "a1", func(ch *Chat) {
			ch.Messages = append([]ChatMsg{{ID: "u0", Role: "user", Text: "x"}, {ID: "a0", Role: "assistant", Text: "y", Sources: note.Sources}}, ch.Messages...)
		}, 409, errAdvisorHeld.Error()},
		"Artifacts only later in the chat": {paid, "a1", func(ch *Chat) {
			ch.Messages = append(ch.Messages, ChatMsg{ID: "u2", Role: "user", Text: "x"}, ChatMsg{ID: "a2", Role: "assistant", Text: "y", Sources: note.Sources})
		}, 200, ""},
		"a paid model, by someone who may pay": {paid, "a1", func(*Chat) {}, 200, ""},
		"a paid model, by someone who may not": {paid, "a1", func(ch *Chat) { ch.Owner = "u2" }, 403, errAdvisorPaid.Error()},
		"a local model, by the same person":    {"model:big-one", "a1", func(ch *Chat) { ch.Owner = "u2" }, 200, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c, ch, do, _, _, _ := opinionRig(t)
			c.mu.Lock()
			c.settings.Advisor = tc.advisor
			c.users = []*User{{ID: adminID, Role: "admin"}, {ID: "u2", Role: "user"}}
			c.mu.Unlock()
			ch.mu.Lock()
			ch.Messages[0].ID, ch.Messages[1].ID = "u1", "a1"
			tc.change(ch)
			i := ch.msgIndex("a1")
			ch.mu.Unlock()
			code, body := do("opinion", `{"msg_id":"`+tc.id+`"}`)
			if code != tc.code || !strings.Contains(body, tc.says) {
				t.Fatalf("%d %s, want %d %q", code, body, tc.code, tc.says)
			}
			if code == 200 {
				if op := waitOpinion(t, ch, i); (op.State == "done") != (tc.advisor != paid) { // there is no key here for the paid one
					t.Errorf("%+v", op)
				}
			}
		})
	}
}

// The mark for outside text comes from any earlier message, and lasts exactly as long as the answer it went into.
func TestOutsideMarkOfAnOpinion(t *testing.T) {
	c, ch, do, _, _, _ := opinionRig(t)
	c.settings.Advisor = "model:big-one"
	id := ch.msgCopy(1).ID
	ch.mu.Lock()
	ch.Messages[0].Outside = true // the question quotes a page, the answer is not marked itself
	ch.mu.Unlock()
	do("opinion", `{"msg_id":"`+id+`"}`)
	if op := waitOpinion(t, ch, 1); !op.Outside {
		t.Fatalf("%+v", op)
	}
	ch.mu.Lock()
	ch.Messages[0].Outside = false // so that only the opinion carries it from here
	ch.mu.Unlock()
	if code, body := do("regenerate", `{"msg_id":"`+id+`","opinion":true}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	ch.mu.Lock()
	during := ch.opinionOutside
	ch.mu.Unlock()
	waitChatIdle(t, ch, 2)
	if !during || !ch.msgCopy(1).Outside {
		t.Fatalf("marked while answering: %v, the answer: %+v", during, ch.msgCopy(1))
	}
	do("regenerate", `{"msg_id":"`+ch.msgCopy(1).ID+`"}`)
	waitChatIdle(t, ch, 2)
	ch.mu.Lock()
	after := ch.opinionOutside
	ch.mu.Unlock()
	if after || ch.msgCopy(1).Outside {
		t.Errorf("an answer without the opinion is still marked: %v, %+v", after, ch.msgCopy(1))
	}
	if chatOutside(&Chat{Messages: []ChatMsg{{Role: "user"}}}) || !chatOutside(&Chat{opinionOutside: true, Messages: []ChatMsg{{Role: "user"}}}) {
		t.Error("an answer with an outside opinion may start work on its own")
	}
}

// An opinion is on disk; one that was still being written when the controller ended is said to have failed, also in a
// version that is not shown.
func TestOpinionAfterARestart(t *testing.T) {
	c, ch, do, _, _, _ := opinionRig(t)
	c.settings.Advisor = "model:big-one"
	do("opinion", `{"msg_id":"`+ch.msgCopy(1).ID+`"}`)
	op := waitOpinion(t, ch, 1)
	reload := func() *Chat {
		again := testController(t)
		again.dataDir = c.dataDir
		again.loadChats()
		got := again.getChat(ch.ID)
		if got == nil {
			t.Fatal("the chat is gone")
		}
		return got
	}
	waitUntil(t, "the opinion to be saved", func() bool { o := reload().msgCopy(1).Opinion; return o != nil && o.State == "done" })
	if got := reload().msgCopy(1).Opinion; got.Text != op.Text || got.Model != "big-one" {
		t.Errorf("%+v, want %+v", got, op)
	}
	ch.mu.Lock()
	ch.Messages[1].Alts = []ChatAlt{{Msgs: []ChatMsg{{ID: "older", Role: "assistant", Text: "x"}}}}
	at := time.Now().Add(-time.Minute)
	ch.setOpinionLocked("older", &ChatOpinion{State: "reading", Model: "big-one", At: at})
	ch.setOpinionLocked(ch.Messages[1].ID, &ChatOpinion{State: "waiting", Model: "big-one", At: at})
	ch.mu.Unlock()
	got := reload().msgCopy(1)
	for what, o := range map[string]*ChatOpinion{"shown": got.Opinion, "older version": got.Alts[0].Msgs[0].Opinion} {
		if o == nil || o.State != "failed" || o.Error != opinionRestart || o.Model != "big-one" || !o.At.Equal(at) {
			t.Errorf("%s: %+v", what, o)
		}
	}
}

// Deleting the chat ends the advisor's work for it, and nothing writes the chat back.
func TestDeletedChatStopsItsOpinion(t *testing.T) {
	c, ch, do, _, big, mu := opinionRig(t)
	c.settings.Advisor = "model:big-one"
	if _, err := c.acquireModelNode(t.Context(), "auto", "big-one", time.Second); err != nil { // busy: the advisor waits
		t.Fatal(err)
	}
	do("opinion", `{"msg_id":"`+ch.msgCopy(1).ID+`"}`)
	c.removeChat(ch.ID)
	waitUntil(t, "the advisor's work to end", func() bool { ch.mu.Lock(); defer ch.mu.Unlock(); return len(ch.opinions) == 0 })
	c.releaseNode("big")
	mu.Lock()
	defer mu.Unlock()
	if len(*big) != 0 {
		t.Error("the advisor was asked about a deleted chat")
	}
	if _, err := os.Stat(filepath.Join(c.chatsDir(), ch.ID+".json")); err == nil {
		t.Error("the chat is on disk again")
	}
}

// A branch takes a finished opinion along, and not one that will never arrive there.
func TestBranchAndOpinions(t *testing.T) {
	c, ch, _, _, _, _ := opinionRig(t)
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/{id}/branch", c.handleChatBranch)
	for state, kept := range map[string]bool{"done": true, "failed": true, "waiting": false, "reading": false} {
		ch.mu.Lock()
		id := ch.Messages[1].ID
		ch.setOpinionLocked(id, &ChatOpinion{State: state})
		ch.mu.Unlock()
		var made struct{ ID string }
		r := chatDo(m, "POST", "/api/chats/"+ch.ID+"/branch", `{"msg_id":"`+id+`"}`)
		json.Unmarshal(r.Body.Bytes(), &made)
		nc := c.getChat(made.ID)
		if nc == nil {
			t.Fatalf("%d %s", r.Code, r.Body)
		}
		if got := nc.msgCopy(1).Opinion; (got != nil) != kept {
			t.Errorf("%s: %+v in the branch", state, got)
		}
		if ch.msgCopy(1).Opinion == nil {
			t.Errorf("%s: gone from the chat itself", state)
		}
	}
}
