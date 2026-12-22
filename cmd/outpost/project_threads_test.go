package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSplitThreadBlocks(t *testing.T) {
	text := "Two things to look at.\n\n[start thread]\nTitle: Review the README\nBrief: Read README.md and list what is missing.\n[/start thread]\n\n" +
		"[START THREAD]\nCompare the two parsers and say which is faster.\n[/start thread]\n" +
		"[start thread]\n\n[/start thread]"
	rest, got := splitThreadBlocks(text)
	if rest != "Two things to look at." {
		t.Fatalf("rest %q", rest)
	}
	if len(got) != 2 {
		t.Fatalf("%d threads: %+v", len(got), got)
	}
	if got[0].title != "Review the README" || got[0].brief != "Read README.md and list what is missing." {
		t.Fatalf("first %+v", got[0])
	}
	if got[1].brief != "Compare the two parsers and say which is faster." || got[1].title == "" {
		t.Fatalf("second %+v", got[1])
	}
	var many strings.Builder
	for i := 0; i < 5; i++ {
		many.WriteString("[start thread]\nTitle: t\nBrief: b\n[/start thread]\n")
	}
	if _, got := splitThreadBlocks(many.String()); len(got) != maxChatThreads {
		t.Fatalf("%d threads, want the cap %d", len(got), maxChatThreads)
	}
}

// The project chat's answer starts a thread: a new conversation of the project with the brief as its
// first message, ParentID set, answered on its own. The first conversation of a project becomes the
// project chat, and only it gets the rule for starting threads.
func TestProjectChatStartsThread(t *testing.T) {
	c := chatController(t)
	dropThreadReportsAtCleanup(t, c)
	p := testProjectIn(t, c, "proj_t", "dice")
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := chatMux(c)
	body, _ := json.Marshal(map[string]any{"project_id": "proj_t", "instructions": "",
		"text": "[start thread]\nTitle: Review the repo\nBrief: Read the files and list what is missing.\n[/start thread]"})
	id := newChatID(t, chatDo(m, "POST", "/api/chats", string(body)))
	main := c.getChat(id)
	waitChatIdle(t, main, 2)
	if p.mainChatID() != id {
		t.Fatalf("project chat %q, want %q", p.mainChatID(), id)
	}
	main.mu.Lock()
	ans := main.Messages[1]
	main.mu.Unlock()
	if len(ans.Threads) != 1 || len(ans.SentTo) != 0 || strings.Contains(ans.Text, "[start thread]") {
		t.Fatalf("answer threads %v text %q", ans.Threads, ans.Text)
	}
	th := c.getChat(ans.Threads[0])
	if th == nil {
		t.Fatal("thread not made")
	}
	waitChatIdle(t, th, 2)
	th.mu.Lock()
	parent, title, pid, first := th.ParentID, th.Title, th.ProjectID, th.Messages[0]
	th.mu.Unlock()
	if parent != id || title != "Review the repo" || pid != "proj_t" || first.Role != "user" || first.Text != "Read the files and list what is missing." {
		t.Fatalf("thread parent %q title %q project %q first %+v", parent, title, pid, first)
	}
	mu.Lock()
	var mainSys, threadSys string
	for _, s := range specs {
		last := s.Messages[len(s.Messages)-1].Content
		switch {
		case strings.Contains(last, "Read the files and list") && !strings.Contains(last, "[start thread]"):
			threadSys = s.Messages[0].Content
		case strings.Contains(last, "[start thread]"):
			mainSys = s.Messages[0].Content
		}
	}
	mu.Unlock()
	if !strings.Contains(mainSys, "This is the project chat") || strings.Contains(mainSys, "This is a thread of the project chat") {
		t.Fatalf("project chat system lacks the thread rule:\n%s", mainSys)
	}
	if !strings.Contains(threadSys, "This is a thread of the project chat") || strings.Contains(threadSys, "This is the project chat") {
		t.Fatalf("thread system:\n%s", threadSys)
	}
	// The list marks the project chat and the thread's parent; the project state names the thread.
	var list []map[string]any
	json.Unmarshal(chatDo(m, "GET", "/api/chats?project=proj_t", "").Body.Bytes(), &list)
	if len(list) != 2 {
		t.Fatalf("list %v", list)
	}
	for _, row := range list {
		switch row["id"] {
		case id:
			if row["main"] != true {
				t.Fatalf("project chat row %v", row)
			}
		case th.ID:
			if row["parent_id"] != id || row["main"] == true {
				t.Fatalf("thread row %v", row)
			}
		}
	}
	if s := c.projectThreadsState(p, p.Owner); !strings.Contains(s, "Review the repo") || !strings.Contains(s, "answered") {
		t.Fatalf("state %q", s)
	}
	// A thread cannot start threads.
	if _, err := c.startProjectThreads(p, th.ID, []threadBlock{{title: "x", brief: "y"}}, false); err == nil {
		t.Fatal("a thread started a thread")
	}
}

// A hand-made thread names its parent; a parent from another project is refused.
func TestNewThreadParentChecked(t *testing.T) {
	c := chatController(t)
	testProjectIn(t, c, "proj_a", "a")
	testProjectIn(t, c, "proj_b", "b")
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := chatMux(c)
	a := newChatID(t, chatDo(m, "POST", "/api/chats", `{"text":"hi","project_id":"proj_a"}`))
	waitChatIdle(t, c.getChat(a), 2)
	if rec := chatDo(m, "POST", "/api/chats", `{"text":"x","project_id":"proj_b","parent_id":"`+a+`"}`); rec.Code != 400 {
		t.Fatalf("cross-project parent: %d %s", rec.Code, rec.Body)
	}
	th := newChatID(t, chatDo(m, "POST", "/api/chats", `{"text":"look into it","project_id":"proj_a","parent_id":"`+a+`"}`))
	ch := c.getChat(th)
	waitChatIdle(t, ch, 2)
	if ch.ParentID != a || c.getProject("proj_a").mainChatID() != a {
		t.Fatalf("parent %q main %q", ch.ParentID, c.getProject("proj_a").mainChatID())
	}
}

// A project with conversations but no recorded project chat gets its oldest non-thread conversation.
func TestEnsureMainChat(t *testing.T) {
	c := chatController(t)
	p := testProjectIn(t, c, "proj_m", "m")
	now := time.Now()
	c.chatMu.Lock()
	c.chats["chat_new"] = &Chat{ID: "chat_new", ProjectID: "proj_m", Created: now, dir: c.chatsDir()}
	c.chats["chat_old"] = &Chat{ID: "chat_old", ProjectID: "proj_m", Created: now.Add(-time.Hour), dir: c.chatsDir()}
	c.chats["chat_thr"] = &Chat{ID: "chat_thr", ProjectID: "proj_m", ParentID: "chat_new", Created: now.Add(-2 * time.Hour), dir: c.chatsDir()}
	c.chatMu.Unlock()
	c.ensureMainChat("proj_m")
	if p.mainChatID() != "chat_old" {
		t.Fatalf("main %q", p.mainChatID())
	}
}

// Listing the chats of a project the caller cannot use does not link the project's main chat.
func TestListChatsChecksAccessBeforeEnsureMainChat(t *testing.T) {
	c := chatController(t)
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "uX", Name: "Xan", Role: roleUser}}
	p := testProjectIn(t, c, "proj_priv", "priv")
	c.chatMu.Lock()
	c.chats["chat_o"] = &Chat{ID: "chat_o", ProjectID: "proj_priv", Created: time.Now(), dir: c.chatsDir()}
	c.chatMu.Unlock()
	list := func(uid string) {
		r := httptest.NewRequest("GET", "/api/chats?project=proj_priv", nil)
		c.withUser(r, c.currentUser(uid))
		c.handleListChats(httptest.NewRecorder(), r)
	}
	list("uX")
	if p.mainChatID() != "" {
		t.Fatalf("a caller without access linked the main chat %q", p.mainChatID())
	}
	list(adminID)
	if p.mainChatID() != "chat_o" {
		t.Fatalf("the owner's list did not link the main chat: %q", p.mainChatID())
	}
}
