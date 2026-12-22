package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChatVersions(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := http.NewServeMux() // the raw handlers, without the sign-in check
	m.HandleFunc("POST /api/chats", c.handleNewChat)
	m.HandleFunc("POST /api/chats/{id}/messages", c.handleChatSend)
	m.HandleFunc("POST /api/chats/{id}/edit", c.handleChatEdit)
	m.HandleFunc("POST /api/chats/{id}/regenerate", c.handleChatRegenerate)
	m.HandleFunc("POST /api/chats/{id}/version", c.handleChatVersion)
	m.HandleFunc("POST /api/chats/{id}/branch", c.handleChatBranch)
	m.HandleFunc("POST /api/chats/{id}/instructions", c.handleChatInstructions)
	do := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec
	}
	var created struct{ ID string }
	json.Unmarshal(do("/api/chats", `{"text":"one","instructions":"Answer in Go."}`).Body.Bytes(), &created)
	id := created.ID
	wait := func() *Chat {
		// Every state these tests wait for ends on an answer, so the count is even; 30 s as waitChatIdle.
		for i := 0; i < 3000; i++ {
			ch := c.getChat(id)
			ch.mu.Lock()
			busy, n := ch.Busy, len(ch.Messages)
			ch.mu.Unlock()
			if busy == "" && n > 0 && n%2 == 0 {
				return ch
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no answer")
		return nil
	}
	texts := func(ch *Chat) string {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		var s []string
		for _, m := range ch.Messages {
			s = append(s, m.Text)
		}
		return strings.Join(s, "|")
	}
	wait()
	mu.Lock()
	if sys := specs[0].Messages[0].Content; !strings.Contains(sys, "Answer in Go.") {
		t.Fatalf("instructions not in system prompt: %q", sys)
	}
	mu.Unlock()
	do("/api/chats/"+id+"/messages", `{"text":"two"}`)
	ch := wait()
	if got := texts(ch); got != "one|echo: one|two|echo: two" {
		t.Fatal(got)
	}
	// Edit the first message: the tail becomes version 0, the new one version 1.
	first := ch.Messages[0].ID
	do("/api/chats/"+id+"/edit", `{"msg_id":"`+first+`","text":"uno"}`)
	ch = wait()
	if got := texts(ch); got != "uno|echo: uno" || ch.Messages[0].Ver != 1 || len(ch.Messages[0].Alts) != 1 {
		t.Fatalf("after edit %s ver %d", got, ch.Messages[0].Ver)
	}
	// Regenerate the answer: two versions of the answer.
	do("/api/chats/"+id+"/regenerate", `{"msg_id":"`+ch.Messages[1].ID+`"}`)
	ch = wait()
	if len(ch.Messages) != 2 || ch.Messages[1].Ver != 1 || len(ch.Messages[1].Alts) != 1 {
		t.Fatalf("after regenerate %+v", ch.Messages)
	}
	// Back to the original first version brings the whole old tail back.
	do("/api/chats/"+id+"/version", `{"msg_id":"`+ch.Messages[0].ID+`","ver":0}`)
	ch = wait()
	if got := texts(ch); got != "one|echo: one|two|echo: two" || ch.Messages[0].Ver != 0 || len(ch.Messages[0].Alts) != 1 {
		t.Fatalf("after switch %s", got)
	}
	// And forward again keeps the regenerated answer's versions.
	do("/api/chats/"+id+"/version", `{"msg_id":"`+ch.Messages[0].ID+`","ver":1}`)
	ch = wait()
	if got := texts(ch); got != "uno|echo: uno" || len(ch.Messages[1].Alts) != 1 {
		t.Fatalf("after switch back %s", got)
	}
	// Branch from the first message.
	var br struct{ ID string }
	json.Unmarshal(do("/api/chats/"+id+"/branch", `{"msg_id":"`+ch.Messages[0].ID+`"}`).Body.Bytes(), &br)
	nb := c.getChat(br.ID)
	if nb == nil || len(nb.Messages) != 1 || nb.Messages[0].Text != "uno" || len(nb.Messages[0].Alts) != 0 || nb.Instructions != "Answer in Go." {
		t.Fatalf("branch %+v", nb)
	}
	// Instructions change, and with "default" become the person's instructions for every chat.
	do("/api/chats/"+id+"/instructions", `{"instructions":"Be brief.","default":true}`)
	if c.getChat(id).Instructions != "Be brief." || c.settings.ChatInstructions != "Be brief." {
		t.Fatal("instructions not saved")
	}
	json.Unmarshal(do("/api/chats", `{"text":"x"}`).Body.Bytes(), &created)
	// A new chat holds no copy of them: they are added when the prompt is built, once, also for the old chat that
	// holds the same text as its own instructions.
	if nc := c.getChat(created.ID); nc.Instructions != "" || !strings.Contains(c.chatSystemPrompt(nc.Instructions, nc.Owner), "in every chat:\nBe brief.") {
		t.Fatalf("the person's instructions should reach a new chat through the prompt: %q", c.chatSystemPrompt(nc.Instructions, nc.Owner))
	}
	if p := c.chatSystemPrompt("Be brief.", ""); strings.Count(p, "Be brief.") != 1 {
		t.Fatalf("instructions repeated: %q", p)
	}
	if p := c.chatSystemPrompt("Answer in Go.", ""); !strings.Contains(p, "in every chat:\nBe brief.") || !strings.Contains(p, "for this chat:\nAnswer in Go.") {
		t.Fatalf("both sets expected: %q", p)
	}
	id = created.ID
	wait()
}

func TestCutTailCapsVersions(t *testing.T) {
	ch := &Chat{Messages: []ChatMsg{{ID: "u", Role: "user", Text: "x"}}}
	for i := 0; i < maxChatVersions+5; i++ {
		all := ch.cutTail(0) // every edit of the only message adds a version
		if len(all) > maxChatVersions-1 {
			t.Fatalf("kept %d versions", len(all))
		}
		ch.Messages = []ChatMsg{{ID: "u", Role: "user", Alts: all, Ver: len(all)}}
	}
}

// CH-2: Regenerate, then a controller restart before the new answer is in: the
// old answer and its versions are still in the saved chat and come back on the
// restart note.
func TestRegenerateThenRestartKeepsTheOldAnswer(t *testing.T) {
	c := chatController(t)
	c.conns = map[string]*nodeConn{} // no node answers: the chat stays busy
	c.lastHB = map[string]*Heartbeat{}
	ch := &Chat{ID: "chat_r", Title: "t", dir: c.chatsDir(), Messages: []ChatMsg{
		{ID: "u1", Role: "user", Text: "question"}, {ID: "a1", Role: "assistant", Text: "the old answer"}}}
	c.chats[ch.ID] = ch
	ch.mu.Lock()
	all := ch.cutTail(1)
	c.beginAnswerLocked(ch, all, len(all)) // unlocks ch.mu
	saved, err := os.ReadFile(filepath.Join(c.chatsDir(), ch.ID+".json"))
	ch.mu.Lock()
	if ch.cancel != nil {
		ch.cancel()
	}
	ch.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// The restart: a new controller reads what was on disk while the answer was on its way.
	c2 := chatController(t)
	os.MkdirAll(c2.chatsDir(), 0o700)
	os.WriteFile(filepath.Join(c2.chatsDir(), ch.ID+".json"), saved, 0o600)
	c2.loadChats()
	got := c2.chats[ch.ID]
	if got == nil || len(got.Messages) != 2 {
		t.Fatalf("loaded %+v", got)
	}
	note := got.Messages[1]
	if note.Error != chatRestartNote || len(note.Alts) != 1 || note.Ver != 1 || len(note.Alts[0].Msgs) != 1 || note.Alts[0].Msgs[0].Text != "the old answer" {
		t.Fatalf("the old answer is gone after the restart: %+v", note)
	}
	if got.PendingAlts != nil || got.PendingVer != 0 {
		t.Fatal("the pending versions should be on the note only")
	}
	waitFor(t, func() bool { ch.mu.Lock(); defer ch.mu.Unlock(); return ch.Busy == "" })
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if n := len(ch.Messages); ch.PendingAlts != nil || len(ch.Messages[n-1].Alts) != 1 {
		t.Fatalf("after the answer the versions belong to it: pending %v, alts %d", ch.PendingAlts, len(ch.Messages[n-1].Alts))
	}
}

// CH-5: a branch of a project conversation is a conversation of that project,
// and a branch of an agent's chat is still an agent's chat with its connectors.
func TestBranchKeepsProjectAgentAndConnectors(t *testing.T) {
	c := chatController(t)
	src := &Chat{ID: "chat_p", Title: "t", dir: c.chatsDir(), ProjectID: "proj_1", ParentID: "chat_main", Agent: true, Connectors: []string{"con_1"},
		Messages: []ChatMsg{{ID: "u1", Role: "user", Text: "question"}, {ID: "a1", Role: "assistant", Text: "answer"}}}
	c.chats[src.ID] = src
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/chats/{id}/branch", c.handleChatBranch)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats/chat_p/branch", strings.NewReader(`{"msg_id":"u1"}`)))
	var br struct{ ID string }
	json.Unmarshal(rec.Body.Bytes(), &br)
	nb := c.getChat(br.ID)
	if rec.Code != 200 || nb == nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if nb.ProjectID != "proj_1" || !nb.Agent || len(nb.Connectors) != 1 || nb.Connectors[0] != "con_1" {
		t.Fatalf("branch lost what the chat was: project %q agent %v connectors %v", nb.ProjectID, nb.Agent, nb.Connectors)
	}
	if nb.ParentID != "" {
		t.Fatalf("a branch is a conversation of its own, not a thread: parent %q", nb.ParentID)
	}
	if !c.chatIsAgent(nb.ID) {
		t.Fatal("the branch of an agent's chat must get no tools")
	}
}

// CH-6 (D1-5): a new chat sent as a command with an attachment and no text is
// refused; it used to panic in appendCommand and leave an empty chat behind.
func TestNewChatCommandNeedsACommand(t *testing.T) {
	c := chatController(t)
	for _, body := range []string{
		`{"command":true,"images":[{"name":"a.png","type":"image/png","data":"iVBORw0KGgo="}]}`,
		`{"command":true,"text":"   ","docs":[{"name":"a.txt","data":"aGk="}]}`,
		`{"command":true,"text":"hello"}`,
	} {
		rec := httptest.NewRecorder()
		c.handleNewChat(rec, httptest.NewRequest("POST", "/api/chats", strings.NewReader(body)))
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), "a command starts with /") {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(c.chats) != 0 {
		t.Fatalf("a refused command left %d chats behind", len(c.chats))
	}
}
