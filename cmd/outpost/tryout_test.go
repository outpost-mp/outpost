package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTryoutReplaysOnlyOwnPlainChats(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	now := time.Now()
	good := func(id, owner, q, a string, age time.Duration) *Chat {
		return &Chat{ID: id, Owner: owner, Title: "T " + id, Updated: now.Add(-age), Messages: []ChatMsg{{Role: "user", Text: q}, {Role: "assistant", Text: a, Model: "old-model", TPS: 4}}}
	}
	c.chatMu.Lock()
	c.chats = map[string]*Chat{
		"mine1":   good("mine1", adminID, "How do I sort a slice?", "Use sort.Slice.", time.Hour),
		"mine2":   good("mine2", adminID, "Explain mutexes", "A mutex locks.", 2*time.Hour),
		"theirs":  good("theirs", "uB", "SECRET question of someone else", "secret", 0),
		"proj":    {ID: "proj", Owner: adminID, ProjectID: "p1", Updated: now, Messages: []ChatMsg{{Role: "user", Text: "project file question"}, {Role: "assistant", Text: "x"}}},
		"outside": {ID: "outside", Owner: adminID, Updated: now, Messages: []ChatMsg{{Role: "user", Text: "q", Outside: true}, {Role: "assistant", Text: "x"}}},
		"slash":   good("slash", adminID, "/status", "ok", 0),
		"failed":  {ID: "failed", Owner: adminID, Updated: now, Messages: []ChatMsg{{Role: "user", Text: "q"}, {Role: "assistant", Text: "", Error: "boom"}}},
	}
	c.chatMu.Unlock()
	got := c.tryoutPrompts(adminID, 10)
	if len(got) != 2 || got[0].Prompt != "How do I sort a slice?" || got[1].Prompt != "Explain mutexes" {
		t.Fatalf("only the two plain chats of the caller, newest first: %+v", got)
	}

	m := http.NewServeMux()
	m.HandleFunc("POST /api/tryouts", c.handleTryoutStart)
	m.HandleFunc("GET /api/tryouts/{id}", c.handleTryoutGet)
	m.HandleFunc("DELETE /api/tryouts/{id}", c.handleTryoutStop)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	if rec := do("POST", "/api/tryouts", `{"node":"ghost"}`); rec.Code != 400 {
		t.Fatalf("offline node -> %d", rec.Code)
	}
	rec := do("POST", "/api/tryouts", `{"node":"n","count":1}`)
	if rec.Code != 200 {
		t.Fatalf("start %d %s", rec.Code, rec.Body)
	}
	var id struct{ ID string }
	json.Unmarshal(rec.Body.Bytes(), &id)
	var tr Tryout
	// Up to 30 s: 3 s was too short for a busy CI runner (Build branch, 2026-12-21: the candidate was still working).
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); {
		tr = Tryout{}
		json.Unmarshal(do("GET", "/api/tryouts/"+id.ID, "").Body.Bytes(), &tr)
		if tr.Done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !tr.Done || len(tr.Items) != 1 {
		t.Fatalf("not done: %+v", tr)
	}
	it := tr.Items[0]
	if it.Candidate.Status != "done" || it.Candidate.Text != "echo: How do I sort a slice?" || it.Original.Text != "Use sort.Slice." || it.Original.Model != "old-model" {
		t.Fatalf("item = %+v", it)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(specs) != 1 || len(specs[0].Messages) != 2 {
		t.Fatalf("only the one question is sent, not the history: %+v", specs)
	}
	if c.peekLiveLocked("n").reserved != 0 {
		t.Fatalf("slot not released: %v", reservedView(c))
	}
	// somebody else cannot read or stop it
	c.tryouts().mu.Lock()
	c.tryouts().m[id.ID].Owner = "uB"
	c.tryouts().mu.Unlock()
	if rec := do("GET", "/api/tryouts/"+id.ID, ""); rec.Code != 404 {
		t.Fatalf("another person's try-out -> %d", rec.Code)
	}
	if rec := do("DELETE", "/api/tryouts/"+id.ID, ""); rec.Code != 404 {
		t.Fatalf("another person's try-out can't be stopped -> %d", rec.Code)
	}
}
