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

// An account update that is refused changes nothing, also not what it named before the part that was refused.
func TestRefusedAccountUpdateChangesNothing(t *testing.T) {
	c := testController(t)
	c.users = []*User{{ID: "u1", Name: "robin", Role: roleUser}}
	name, role := "kim", "owner"
	r := httptest.NewRequest("POST", "/api/users/u1", nil)
	r.SetPathValue("id", "u1")
	if code, _ := c.updateUser(r, userChange{Name: &name, Role: &role}); code != 400 {
		t.Fatal(code)
	}
	if c.users[0].Name != "robin" {
		t.Errorf("the name is now %q", c.users[0].Name)
	}
}

// The audit page goes on into the older file when the log has just rolled over.
func TestAuditPageReadsPastARollover(t *testing.T) {
	c := testController(t)
	writeAt(t, filepath.Join(c.dataDir, "audit.log.1"), `{"action":"older"}`+"\n"+`{"action":"old"}`+"\n")
	writeAt(t, filepath.Join(c.dataDir, "audit.log"), `{"action":"new"}`+"\n")
	w := httptest.NewRecorder()
	c.handleAudit(w, httptest.NewRequest("GET", "/api/audit", nil))
	var got []auditEntry
	json.Unmarshal(w.Body.Bytes(), &got)
	if len(got) != 3 || got[0].Action != "new" || got[2].Action != "older" {
		t.Errorf("%+v", got)
	}
}

// Views of a share link less than a minute apart are on disk after a restart, and a stream of them is saved now and then
// without one.
func TestShareViewsSurviveARestart(t *testing.T) {
	c := testController(t)
	c.tasks["t1"] = &Task{ID: "t1", Owner: adminID}
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}}
	token := shareTokenPrefix + "abc"
	c.shares = []*TaskShare{{ID: "shr_1", Hash: shareHash(token), TaskID: "t1", Owner: adminID}}
	onDisk := func() int {
		c.files.flush()
		var s []*TaskShare
		b, _ := os.ReadFile(c.taskSharesPath())
		json.Unmarshal(b, &s)
		if len(s) == 0 {
			return 0
		}
		return s[0].Views
	}
	for range 3 {
		if c.shareLookup(token, true) == nil {
			t.Fatal("no task")
		}
	}
	// A minute after the last save, though not after the last view: saved.
	c.shareMu.Lock()
	c.sharesViewSaved = time.Now().Add(-2 * time.Minute)
	c.shareMu.Unlock()
	c.shareLookup(token, true)
	if n := onDisk(); n != 4 {
		t.Errorf("%d views on disk after a minute of views, want 4", n)
	}
	c.shareLookup(token, true)
	c.flushState() // as a stop does
	if n := onDisk(); n != 5 {
		t.Errorf("%d views on disk after a stop, want 5", n)
	}
}

// A node renamed while it stayed connected takes its automatic name along.
func TestHostRenamedWhileConnected(t *testing.T) {
	c := testController(t)
	c.nodes = map[string]*NodeRec{"a": {ID: "a", Name: "oldbox", Hello: &Hello{Hostname: "oldbox"}}}
	c.handleNodeMessage("a", &Envelope{Type: "node.hello_update", Body: mustJSON(t, Hello{Hostname: "newbox"})})
	c.mu.Lock()
	defer c.mu.Unlock()
	if got := c.nodes["a"].Name; got != "newbox" {
		t.Errorf("the node is still %q", got)
	}
}

// The "need" sent with the first message of a new chat counts, as with every later one.
func TestNewChatKeepsItsNeed(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	w := httptest.NewRecorder()
	c.handleNewChat(w, httptest.NewRequest("POST", "/api/chats", strings.NewReader(`{"text":"hello","need":"coding"}`)))
	var made struct{ ID string }
	json.Unmarshal(w.Body.Bytes(), &made)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	ch := c.getChat(made.ID)
	var need string
	waitFor(t, func() bool {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		if ch.Busy != "" || len(ch.Messages) < 2 {
			return false
		}
		need = ch.Messages[1].Need
		return true
	})
	if need != needCoding {
		t.Errorf("answered for %q", need)
	}
}

// Indexing a file again takes the place of its passages, so they do not count twice against the folder's limit.
func TestReindexDoesNotCountAFileTwice(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	r.upload(v.ID, "a.txt", "The pump.")
	r.idle(s)
	s.mu.Lock()
	for len(s.idx.ps) < maxStashPassages { // a full folder
		s.idx.ps = append(s.idx.ps, Passage{Res: "other"})
		s.idx.vecs = append(s.idx.vecs, s.idx.vecs[:s.idx.dim]...)
	}
	s.Resources[0].Status, s.working = resQueued, true
	s.mu.Unlock()
	r.c.stashWork(s)
	if x := s.Resources[0]; x.Status != resReady {
		t.Errorf("%s: %s", x.Status, x.Error)
	}
}

// A rewritten file that is too large to keep is gone for the next program, not there in its old version.
func TestTooLargeRewriteLeavesNoOldVersion(t *testing.T) {
	r := &codeRunner{}
	r.keep("a.txt", []byte("old"))
	r.made = map[string][]byte{"b.txt": []byte("from an earlier answer")}
	big := make([]byte, maxRunCarry+1)
	r.keep("a.txt", big)
	r.keep("b.txt", big)
	for _, f := range r.runInputs("main.py", "") {
		if f.Path == "out/a.txt" || f.Path == "out/b.txt" {
			t.Errorf("%s still goes to the next program", f.Path)
		}
	}
	if r.carryBytes != 0 {
		t.Errorf("%d bytes counted", r.carryBytes)
	}
	r.keep("a.txt", []byte("new"))
	if string(r.carry["a.txt"]) != "new" || r.carryBytes != 3 {
		t.Errorf("%q, %d", r.carry["a.txt"], r.carryBytes)
	}
}

// A rewrite that does not come back (too large) takes the old version out of out/ too; the same file again does not.
func TestRewriteNotReturnedLeavesNoOldVersion(t *testing.T) {
	r := &codeRunner{}
	r.keep("a.csv", []byte("old"))
	r.keep("b.csv", []byte("same"))
	run := &CodeRun{}
	out := r.report(run, &ExecOutput{}, &JobResult{Files: []FileEntry{
		{Path: "out/a.csv", Bytes: maxRunFile + 1, SHA256: "0"},
		{Path: "out/b.csv", Bytes: 4, SHA256: sha256Hex([]byte("same"))},
	}}, "")
	if r.carry["a.csv"] != nil || string(r.carry["b.csv"]) != "same" || r.carryBytes != 4 {
		t.Errorf("%v, %d", r.carry, r.carryBytes)
	}
	if !strings.Contains(out, "out/a.csv is too large to carry on") || strings.Contains(out, "out/b.csv is too") {
		t.Error(out)
	}
}
