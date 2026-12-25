package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for memory that mutation testing (testing/mutate) showed were missing: whose facts go where, and that a
// fact is not lost when saving fails.

// memRig sends memory requests as one person.
func memRig(t *testing.T) (*Controller, func(user, method, path, body string) (int, string)) {
	c, _, _ := clusterFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/memory", c.handleListMemory)
	mux.HandleFunc("POST /api/memory", c.handleAddMemory)
	mux.HandleFunc("POST /api/memory/{id}", c.handleEditMemory)
	mux.HandleFunc("DELETE /api/memory/{id}", c.handleDeleteMemory)
	mux.HandleFunc("POST /api/memory/suggestion", c.handleMemorySuggestion)
	return c, func(user, method, path, body string) (int, string) {
		t.Helper()
		i := slices.IndexFunc(c.users, func(u *User) bool { return u.ID == user })
		w, r := httptest.NewRecorder(), httptest.NewRequest(method, path, strings.NewReader(body))
		c.withUser(r, c.users[i])
		mux.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
}

func TestMemoryIsEachPersonsOwn(t *testing.T) {
	c, do := memRig(t)
	add := func(user, body string) Memory {
		t.Helper()
		code, out := do(user, "POST", "/api/memory", body)
		var m Memory
		json.Unmarshal([]byte(out), &m)
		if code != 200 || m.ID == "" {
			t.Fatalf("add %s: %d %s", body, code, out)
		}
		return m
	}
	mine, theirs := add(adminID, `{"text":"Uses metric units.","source":"a note"}`), add("u1", `{"text":"Uses metric units."}`)
	if mine.ID == theirs.ID || mine.Source != "a note" || mine.Created.IsZero() {
		t.Fatalf("two people's facts: %+v %+v", mine, theirs)
	}
	if again := add(adminID, `{"text":"uses METRIC units."}`); again.ID != mine.ID {
		t.Fatal("the same fact was saved twice")
	}
	var list struct {
		Memories []Memory
		Tokens   int
	}
	_, out := do("u1", "GET", "/api/memory", "")
	json.Unmarshal([]byte(out), &list)
	if len(list.Memories) != 1 || list.Memories[0].ID != theirs.ID || list.Tokens != (len("Uses metric units.")+3+3)/4 {
		t.Fatalf("sam's list: %s", out)
	}
	// A fact for one project is not told elsewhere, and is a different fact from the same words for everywhere.
	c.projects = map[string]*Project{"p1": &Project{ID: "p1", Name: "Shed", Owner: adminID, dir: t.TempDir()}}
	inProject := add(adminID, `{"text":"Uses metric units.","project":"p1"}`)
	add(adminID, `{"text":"Cedar only.","project":"p1"}`)
	if inProject.ID == mine.ID {
		t.Fatal("a project's fact was taken for the one for everywhere")
	}
	if got := c.mem().forScope(adminID, ""); !slices.Equal(got, []string{"Uses metric units."}) {
		t.Errorf("outside the project: %q", got)
	}
	if got := c.mem().forScope(adminID, "p1"); len(got) != 3 {
		t.Errorf("in the project: %q", got)
	}
	if got := c.mem().forScope("u1", "p1"); len(got) != 1 {
		t.Errorf("someone else in the project: %q", got)
	}
	// Someone else's project cannot be named, when adding or when moving a fact.
	if code, _ := do("u1", "POST", "/api/memory", `{"text":"x fact","project":"p1"}`); code != 400 {
		t.Errorf("a fact for someone else's project: %d", code)
	}
	if code, _ := do("u1", "POST", "/api/memory/"+theirs.ID, `{"project":"p1"}`); code != 400 {
		t.Errorf("a fact moved to someone else's project: %d", code)
	}
	if code, out := do(adminID, "POST", "/api/memory/"+mine.ID, `{"project":"p1"}`); code != 200 || !strings.Contains(out, `"project":"p1"`) || !strings.Contains(out, "metric") {
		t.Errorf("moved to a project: %d %s", code, out)
	}
	for _, body := range []string{`{`, `{"text":" \" "}`} {
		if code, _ := do(adminID, "POST", "/api/memory/"+mine.ID, body); code != 400 {
			t.Errorf("edit with %s: %d", body, code)
		}
	}
	for _, m := range []string{"POST", "DELETE"} {
		if code, _ := do(adminID, m, "/api/memory/mem_none", `{"text":"other"}`); code != 404 {
			t.Errorf("%s on a fact that is gone: %d", m, code)
		}
	}
}

func TestMemoryTextIsCutBetweenLetters(t *testing.T) {
	if got := cleanMemory(strings.Repeat("a", maxMemoryChars)); len(got) != maxMemoryChars {
		t.Errorf("a fact of just the limit was cut to %d", len(got))
	}
	// The page counts letters, and so does this: a fact of the limit is whole in every alphabet.
	for _, l := range []string{"é", "ж", "記"} {
		if got := cleanMemory(strings.Repeat(l, maxMemoryChars+5)); got != strings.Repeat(l, maxMemoryChars) {
			t.Errorf("%s: %d bytes kept", l, len(got))
		}
		if got := clipInstructions(strings.Repeat(l, maxInstructions+5)); got != strings.Repeat(l, maxInstructions) {
			t.Errorf("instructions in %s: %d bytes kept", l, len(got))
		}
	}
}

// A memory file that cannot be read is kept aside: the next save would write over every fact in it.
func TestMemoryDamagedFileIsKept(t *testing.T) {
	c, do := memRig(t)
	p := filepath.Join(c.dataDir, "memory.json")
	const half = `[{"id":"mem_1","text":"Allergic to nuts."},{"id":"mem_2","te`
	os.WriteFile(p, []byte(half), 0o600)
	memories.done = false
	if code, _ := do(adminID, "POST", "/api/memory", `{"text":"New fact."}`); code != 200 {
		t.Fatalf("add: %d", code)
	}
	if b, _ := os.ReadFile(p + ".bad"); string(b) != half {
		t.Errorf("the damaged file was not kept: %q", b)
	}
	memories.done = false
	if got := c.mem().all(); len(got) != 1 || got[0].Text != "New fact." {
		t.Errorf("after a restart: %+v", got)
	}
}

// When the controller's disk is full or read-only, the page is told and the list stays as it is on disk.
func TestMemorySaveFailureChangesNothing(t *testing.T) {
	c, do := memRig(t)
	for _, f := range []string{"First fact.", "Second fact.", "Third fact."} {
		if _, _, err := c.addMemory(adminID, f, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	want := c.mem().all()
	ch := c.chats["chat_a"]
	ch.Messages = []ChatMsg{{ID: "a1", Role: "assistant", Text: "ok", Suggest: "Fourth fact."}}
	p := filepath.Join(c.dataDir, "memory.json")
	os.Remove(p)
	os.MkdirAll(filepath.Join(p, "in-the-way"), 0o755)
	for _, q := range [][3]string{{"POST", "/api/memory", `{"text":"Fifth fact."}`}, {"POST", "/api/memory/" + want[0].ID, `{"text":"Changed."}`},
		{"DELETE", "/api/memory/" + want[1].ID, ""}, {"POST", "/api/memory/suggestion", `{"chat":"chat_a","msg":"a1","text":"Fourth fact."}`}} {
		if code, out := do(adminID, q[0], q[1], q[2]); code != 500 || !strings.Contains(out, "error") {
			t.Errorf("%s %s: %d %s", q[0], q[1], code, out)
		}
		if got := c.mem().all(); !slices.Equal(got, want) {
			t.Fatalf("after %s %s: %+v", q[0], q[1], got)
		}
	}
	if ch.Messages[0].Suggest != "Fourth fact." {
		t.Error("the suggestion was taken away although it was not saved")
	}
}

func TestMemorySuggestionAnswers(t *testing.T) {
	c, do := memRig(t)
	const path = "/api/memory/suggestion"
	c.projects = map[string]*Project{"p1": &Project{ID: "p1", Name: "Shed", Owner: adminID, dir: t.TempDir()}}
	a := c.chats["chat_a"]
	a.Title, a.Messages = "Units", []ChatMsg{{ID: "a1", Suggest: "One."}, {ID: "a2", Suggest: "Two."}}
	for name, q := range map[string]struct {
		body string
		code int
	}{
		"no chat named":           {`{"text":"x"}`, 400},
		"broken":                  {`{`, 400},
		"someone else's chat":     {`{"chat":"chat_a","msg":"a1","text":"x fact"}`, 404},
		"a chat that is gone":     {`{"chat":"chat_none","msg":"a1"}`, 404},
		"someone else's project":  {`{"project":"p1","msg":"a1","text":"x fact"}`, 404},
		"a project that is gone":  {`{"project":"p9","msg":"a1"}`, 404},
		"someone else's, dismiss": {`{"chat":"chat_a","msg":"a1"}`, 404},
	} {
		if code, out := do("u1", "POST", path, q.body); code != q.code {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	if a.Messages[0].Suggest != "One." || len(c.mem().all()) != 0 {
		t.Fatal("a refused answer changed something")
	}
	// Dismissing takes only that card away and saves nothing.
	if code, _ := do(adminID, "POST", path, `{"chat":"chat_a","msg":"a1","text":"  "}`); code != 200 || a.Messages[0].Suggest != "" || a.Messages[1].Suggest != "Two." || len(c.mem().all()) != 0 {
		t.Fatalf("dismiss: %d %+v", code, a.Messages)
	}
	if b, _ := os.ReadFile(filepath.Join(c.chatsDir(), "chat_a.json")); strings.Contains(string(b), "One.") || !strings.Contains(string(b), "Two.") {
		t.Errorf("the dismissed card comes back after a restart: %s", b)
	}
	// In a project's conversation the fact is for that project.
	a.ProjectID = "p1"
	if code, _ := do(adminID, "POST", path, `{"chat":"chat_a","msg":"a2","text":"Two."}`); code != 200 || a.Messages[1].Suggest != "" {
		t.Fatalf("remember: %d", code)
	}
	if got := c.mem().all(); len(got) != 1 || got[0].Project != "p1" || got[0].Owner != adminID || got[0].Source != `from "Units"` || time.Since(got[0].Created) > time.Minute {
		t.Fatalf("saved: %+v", got)
	}
}
