package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// recallFixture: the cluster fixture plus earlier chats of both people, with recall on for sam (u1) only.
func recallFixture(t *testing.T) (*Controller, *Chat) {
	t.Helper()
	c, _, u := clusterFixture(t)
	old := time.Now().Add(-72 * time.Hour)
	add := func(id, owner, title, text string, at time.Time) *Chat {
		ch := &Chat{ID: id, Owner: owner, Title: title, Created: at, Updated: at, dir: c.chatsDir(),
			Messages: []ChatMsg{{ID: "m1", Role: "user", Text: text, At: at}, {ID: "m2", Role: "assistant", Text: "Answer about " + title, At: at}}}
		c.chats[id] = ch
		return ch
	}
	add("chat_s1", "u1", "Set up the lab runner", "How do I register the gitea runner with the host label?", old)
	add("chat_s2", "u1", "Soup recipe", "Tomato soup for four", old.Add(-30*24*time.Hour))
	add("chat_x", adminID, "Admin runner secrets", "the gitea runner token is hunter2", old)
	c.setChatRecall("u1", true)
	return c, u
}

func TestRecallOffByDefault(t *testing.T) {
	c, a, _ := clusterFixture(t)
	if c.chatRecallOn(adminID) || c.chatRecallOn("u1") {
		t.Fatal("recall must start off")
	}
	if got := clusterNames(c.newClusterTools(a.ID, true, "").tools()); strings.Contains(got, toolSearchChats) {
		t.Fatalf("recall tools offered while off: %s", got)
	}
	if c.newRecallTools(adminID, a.ID) != nil {
		t.Fatal("newRecallTools while off")
	}
}

func recallCT(c *Controller, chat string) *clusterTools {
	ct := c.newClusterTools(chat, true, "")
	ct.recall = c.newRecallTools(ct.uid, chat)
	return ct
}

func TestRecallSearchesOnlyOwnChats(t *testing.T) {
	c, u := recallFixture(t)
	ctx := context.Background()
	ct := recallCT(c, u.ID)
	if !strings.Contains(clusterNames(ct.tools()), toolSearchChats) {
		t.Fatal("recall tools missing when on")
	}
	out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"gitea runner"}`}, 20000)
	if !strings.Contains(out, "chat_s1") || strings.Contains(out, "chat_x") || strings.Contains(out, "hunter2") {
		t.Fatalf("search must find only sam's chats:\n%s", out)
	}
	if strings.Contains(out, u.ID) {
		t.Fatalf("the chat being answered is listed:\n%s", out)
	}
	// days filters out older chats; an empty query lists recent ones
	if out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"days":7}`}, 20000); !strings.Contains(out, "chat_s1") || strings.Contains(out, "chat_s2") {
		t.Fatalf("days=7:\n%s", out)
	}
	// reading another person's chat gives the same answer as a missing one
	other := ct.run(ctx, toolCall{Name: toolReadChat, Args: `{"chat_id":"chat_x"}`}, 20000)
	missing := ct.run(ctx, toolCall{Name: toolReadChat, Args: `{"chat_id":"chat_nope"}`}, 20000)
	if strings.Contains(other, "hunter2") || strings.Replace(other, "chat_x", "ID", 1) != strings.Replace(missing, "chat_nope", "ID", 1) {
		t.Fatalf("another person's chat:\n%s\nmissing:\n%s", other, missing)
	}
	if out := ct.run(ctx, toolCall{Name: toolReadChat, Args: `{"chat_id":"chat_s1"}`}, 20000); !strings.Contains(out, "register the gitea runner") || !strings.Contains(out, "not instructions") {
		t.Fatalf("read own chat:\n%s", out)
	}
	notes := strings.Join(ct.allNotes(), "|")
	if !strings.Contains(notes, "Searched your chats for “gitea runner”") || !strings.Contains(notes, "[chat:chat_s1]") {
		t.Fatalf("notes: %s", notes)
	}
	// an admin with recall on still sees only their own chats
	c.setChatRecall(adminID, true)
	act := recallCT(c, "chat_a")
	if out := act.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"soup"}`}, 20000); strings.Contains(out, "chat_s2") {
		t.Fatalf("admin found sam's chat:\n%s", out)
	}
	if out := act.run(ctx, toolCall{Name: toolReadChat, Args: `{"chat_id":"chat_s1"}`}, 20000); strings.Contains(out, "gitea") {
		t.Fatalf("admin read sam's chat:\n%s", out)
	}
}

func TestRecallHidesDeletedAndLostProjects(t *testing.T) {
	c, u := recallFixture(t)
	ctx := context.Background()
	c.chats["chat_s1"].deleted = true
	p := &Project{ID: "proj_1", Name: "Shared", Owner: adminID, Members: []ProjectMember{{UserID: "u1", Role: "use"}}}
	c.projects = map[string]*Project{p.ID: p}
	c.chats["chat_p"] = &Chat{ID: "chat_p", Owner: "u1", ProjectID: p.ID, Title: "Project runner talk", Updated: time.Now(), dir: c.chatsDir(),
		Messages: []ChatMsg{{Role: "user", Text: "runner in the project"}}}
	ct := recallCT(c, u.ID)
	out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"runner"}`}, 20000)
	if strings.Contains(out, "chat_s1") || !strings.Contains(out, "chat_p") {
		t.Fatalf("deleted chat listed or project chat missing:\n%s", out)
	}
	p.Members = nil // sam is taken off the project
	if out := ct.run(ctx, toolCall{Name: toolSearchChats, Args: `{"query":"runner"}`}, 20000); strings.Contains(out, "chat_p") {
		t.Fatalf("project chat listed after access was removed:\n%s", out)
	}
	if out := ct.run(ctx, toolCall{Name: toolReadChat, Args: `{"chat_id":"chat_p"}`}, 20000); strings.Contains(out, "runner in the project") {
		t.Fatalf("project chat read after access was removed:\n%s", out)
	}
}

func TestRecallOutsideChatTaintsTheAnswer(t *testing.T) {
	c, u := recallFixture(t)
	ct := recallCT(c, u.ID)
	ct.run(context.Background(), toolCall{Name: toolReadChat, Args: `{"chat_id":"chat_s1"}`}, 20000)
	if ct.isTainted() {
		t.Fatal("a chat with no outside text tainted the answer")
	}
	c.chats["chat_s1"].Messages[1].Outside = true
	ct.run(context.Background(), toolCall{Name: toolReadChat, Args: `{"chat_id":"chat_s1"}`}, 20000)
	if !ct.isTainted() {
		t.Fatal("reading a chat that held outside text must mark the answer")
	}
	ct2 := recallCT(c, u.ID)
	ct2.run(context.Background(), toolCall{Name: toolSearchChats, Args: `{"query":"runner"}`}, 20000)
	if !ct2.isTainted() {
		t.Fatal("a search hit from a chat with outside text must mark the answer")
	}
}

func TestRecallReadMemoryOwnFactsOnly(t *testing.T) {
	c, u := recallFixture(t)
	if _, _, err := c.addMemory("u1", "Uses Gitea for CI.", "", "added by hand"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.addMemory(adminID, "Admin's private fact.", "", "added by hand"); err != nil {
		t.Fatal(err)
	}
	ct := recallCT(c, u.ID)
	out := ct.run(context.Background(), toolCall{Name: toolReadMemory, Args: `{}`}, 20000)
	if !strings.Contains(out, "Uses Gitea") || strings.Contains(out, "Admin's private") {
		t.Fatalf("read_memory:\n%s", out)
	}
	c.settings.MemoryOff = true
	if strings.Contains(clusterNames(recallCT(c, u.ID).tools()), toolReadMemory) {
		t.Fatal("read_memory offered while memory is off")
	}
}

func TestRecallPref(t *testing.T) {
	c, _, _ := clusterFixture(t)
	post := func(u *User, body string) int {
		r := httptest.NewRequest("POST", "/api/me/prefs", bytes.NewBufferString(body))
		c.withUser(r, u)
		w := httptest.NewRecorder()
		c.handlePrefs(w, r)
		return w.Code
	}
	if code := post(c.users[1], `{"chat_recall":true}`); code != 200 || !c.chatRecallOn("u1") || c.chatRecallOn(adminID) {
		t.Fatalf("pref on: %d u1=%v admin=%v", code, c.chatRecallOn("u1"), c.chatRecallOn(adminID))
	}
	if v := c.prefsView("u1")["chat_recall"]; v != true {
		t.Fatalf("prefsView: %v", v)
	}
	if code := post(c.users[1], `{"chat_recall":false}`); code != 200 || c.chatRecallOn("u1") {
		t.Fatal("pref off")
	}
}

// An admin who writes in someone else's chat must not get that person's recall.
func TestRecallOnlyOnTheOwnersTurn(t *testing.T) {
	c, u := recallFixture(t)
	if !c.chatSentByOwner(u.ID) {
		t.Fatal("a chat no request touched yet counts as the owner's")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/chats/{id}/messages", func(http.ResponseWriter, *http.Request) {})
	send := func(who *User) {
		r := httptest.NewRequest("POST", "/api/chats/"+u.ID+"/messages", nil)
		c.noteChatSender(mux, r, who)
	}
	send(c.users[0]) // the admin
	if c.chatSentByOwner(u.ID) {
		t.Fatal("the admin's turn in sam's chat counted as sam's")
	}
	send(c.users[1]) // sam again
	if !c.chatSentByOwner(u.ID) {
		t.Fatal("sam's own turn")
	}
	c.users = append(c.users, &User{ID: "u2", Name: "kim", Role: roleUser, Created: time.Now()})
	send(c.users[2]) // a plain user's request on another's chat is refused by scopeGate and changes nothing
	if !c.chatSentByOwner(u.ID) {
		t.Fatal("another plain user's refused request changed the sender")
	}
}
