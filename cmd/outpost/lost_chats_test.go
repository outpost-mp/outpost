package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func lostController(t *testing.T) *Controller {
	c := testController(t)
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u1", Name: "bea", Role: "user"}}
	os.MkdirAll(c.chatsDir(), 0o700)
	put := func(name, s string) { writeAt(t, filepath.Join(c.chatsDir(), name), s) }
	put("a.json.bak", `{"id":"a","title":"Mine","messages":[{"role":"user","content":"hi"}]}`)
	put("b.json.bak", `{"id":"b","title":"Theirs","owner":"u1","project_id":"gone"}`)
	put("c.json.bak", `{"id":"c","title":"Orphan","owner":"nobody"}`)
	put("d.json.bak", `{"id":"d"`)
	c.loadChats()
	return c
}

func lostFor(c *Controller, u *User) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, l := range c.lostChatsLocked(u) {
		s := l.ID + ":" + l.Title
		if l.Restore {
			s += "+"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestLostChatsAreAskedOfTheirOwner(t *testing.T) {
	c := lostController(t)
	if got := lostFor(c, c.users[0]); got != "a:Mine+ c: d:" {
		t.Errorf("admin sees %q", got)
	}
	if got := lostFor(c, c.users[1]); got != "b:Theirs+" {
		t.Errorf("user sees %q", got)
	}
}

func TestLostChatsRestoreAndDelete(t *testing.T) {
	c := lostController(t)
	call := func(u *User, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/lost-chats", strings.NewReader(body))
		c.withUser(r, u)
		w := httptest.NewRecorder()
		c.handleLostChats(w, r)
		return w.Code
	}
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(c.chatsDir(), name))
		return err == nil
	}
	// Somebody else's and an orphan cannot be restored, and somebody else's cannot be deleted.
	call(c.users[1], `{"action":"delete","ids":["a","c","d"]}`)
	call(c.users[0], `{"action":"delete","ids":["b"]}`)
	call(c.users[0], `{"action":"restore","ids":["b","c","d"]}`)
	for _, n := range []string{"a.json.bak", "b.json.bak", "c.json.bak", "d.json.bak"} {
		if !has(n) {
			t.Errorf("%s is gone", n)
		}
	}
	if len(c.chats) != 0 {
		t.Fatalf("restored %v", c.chats)
	}
	if code := call(c.users[1], `{"action":"restore","ids":["b"]}`); code != 200 {
		t.Fatal(code)
	}
	if ch := c.chats["b"]; ch == nil || ch.ProjectID != "" || !has("b.json") || !has("b.json.bak") {
		t.Fatalf("b is not back as a plain chat: %+v", ch)
	}
	if code := call(c.users[0], `{"action":"delete","ids":["a","c","d"]}`); code != 200 {
		t.Fatal(code)
	}
	for _, n := range []string{"a.json", "a.json.bak", "c.json.bak", "d.json.bak"} {
		if has(n) {
			t.Errorf("%s is still there", n)
		}
	}
	if got := lostFor(c, c.users[0]) + lostFor(c, c.users[1]); got != "" {
		t.Errorf("still asked about %q", got)
	}
}

func TestDeletingAnAccountTakesItsMissingChats(t *testing.T) {
	c := lostController(t)
	o := c.ownedBy("u1")
	if len(o.chats) != 1 || o.chats[0] != "b" || !c.removeChat("b") {
		t.Fatalf("owned %v", o.chats)
	}
	if _, err := os.Stat(filepath.Join(c.chatsDir(), "b.json.bak")); err == nil {
		t.Error("the copy is still there")
	}
}

// A project's conversation is made anew under its old id: the notice about the old one must not delete the new one.
func TestLostChatsSpareOneThatExistsAgain(t *testing.T) {
	c := lostController(t)
	c.chats["a"] = &Chat{ID: "a", dir: c.chatsDir()}
	r := httptest.NewRequest(http.MethodPost, "/api/lost-chats", strings.NewReader(`{"action":"delete","ids":["a"]}`))
	c.withUser(r, c.users[0])
	c.handleLostChats(httptest.NewRecorder(), r)
	if c.chats["a"] == nil || strings.Contains(lostFor(c, c.users[0]), "a:") {
		t.Errorf("chats %v, asked about %q", c.chats, lostFor(c, c.users[0]))
	}
}

// A project's conversation whose project is gone comes back as a plain chat, which the project's planner does not answer.
func TestRestoredConversationOfAGoneProjectHasAModel(t *testing.T) {
	c := lostController(t)
	writeAt(t, filepath.Join(c.chatsDir(), "p.json.bak"), `{"id":"p","title":"Project chat","project_id":"gone","node":"`+chatPlanner+`"}`)
	c.noteLostChat("p")
	if err := c.restoreLostChat("p"); err != nil {
		t.Fatal(err)
	}
	saved, _ := os.ReadFile(filepath.Join(c.chatsDir(), "p.json"))
	if ch := c.chats["p"]; ch.Node != "auto" || !strings.Contains(string(saved), `"node": "auto"`) {
		t.Fatalf("node %q, saved %s", ch.Node, saved)
	}
}
