package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What a crash at the wrong moment did, found by testing/crash_drill.py. Each test puts the data folder in the state
// that the crash left, or looks at the disk at the moment the answer goes out.

// An answer that a change is done goes out after the change is on disk: a crash in between lost a new API token and
// brought a revoked one back.
func TestAnswersWaitForTheDisk(t *testing.T) {
	asyncStateWrites = true
	defer func() { asyncStateWrites = false }()
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"nd_1": {ID: "nd_1"}}, sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{}}
	do := func(h http.HandlerFunc, method, path, body string, vals ...string) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for i := 0; i < len(vals); i += 2 {
			r.SetPathValue(vals[i], vals[i+1])
		}
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	onDisk := func(path string) string { b, _ := os.ReadFile(path); return string(b) }
	for i := 0; i < 30; i++ { // the write used to take part of a millisecond longer than the answer
		var tok struct{ ID, Token string }
		_ = json.Unmarshal([]byte(do(c.handleNewAPIToken, "POST", "/api/apitokens", `{"name":"script"}`)), &tok)
		if !strings.Contains(onDisk(c.apiTokensPath()), hashAPIToken(tok.Token)) {
			t.Fatal("a new token was announced before it was on disk")
		}
		do(c.handleRevokeAPIToken, "DELETE", "/api/apitokens/x", "", "id", tok.ID)
		if strings.Contains(onDisk(c.apiTokensPath()), hashAPIToken(tok.Token)) {
			t.Fatal("a token was called revoked while it was still on disk")
		}
		name := "profile" + strings.Repeat("x", i)
		do(c.handleSaveLoadProfile, "POST", "/api/nodes/nd_1/profiles", `{"name":"`+name+`","model":"m"}`, "id", "nd_1")
		if !strings.Contains(onDisk(c.nodesPath()), `"`+name+`"`) {
			t.Fatal("a node's change was announced before it was on disk")
		}
		do(c.handleDeleteLoadProfile, "DELETE", "/api/nodes/nd_1/profiles/x", "", "id", "nd_1", "name", name)
		if strings.Contains(onDisk(c.nodesPath()), `"`+name+`"`) {
			t.Fatal("a node's change was announced before it was on disk")
		}
	}
}

// settle waits for what was handed over before it was called, also when newer contents took its place in the line.
func TestSettleWaitsForReplacedWrites(t *testing.T) {
	var a asyncFiles
	p := filepath.Join(t.TempDir(), "x.json")
	a.settle(p) // nothing handed over yet
	for i := 0; i < 200; i++ {
		a.queue(p, []byte(`"old"`), 0o600, keepPlain)
		done := make(chan struct{})
		go func() { a.settle(p); close(done) }()
		a.queue(p, []byte(`"new"`), 0o600, keepPlain)
		a.settle(p)
		if b, _ := os.ReadFile(p); string(b) != `"new"` {
			t.Fatalf("have %s", b)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("a write that was replaced by a newer one is waited for without end")
		}
	}
}

// The first start makes the certificate in three steps. Cut off after any of them, the next start works; an existing
// certificate is never replaced.
func TestCertificateCutOffWhileMade(t *testing.T) {
	d := t.TempDir()
	crt, key := filepath.Join(d, "tls.crt"), filepath.Join(d, "tls.key")
	_, first, err := loadOrCreateCert(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(key, key+".new"); err != nil { // before the last step
		t.Fatal(err)
	}
	if _, fp, err := loadOrCreateCert(d); err != nil || fp != first {
		t.Fatalf("the pair was not completed: %v", err)
	}
	if err := os.Rename(key, key+".new"); err != nil { // before the certificate was there
		t.Fatal(err)
	}
	os.Remove(crt)
	if _, fp, err := loadOrCreateCert(d); err != nil || fp == first {
		t.Fatalf("no new certificate: %v", err)
	}
	if err := os.WriteFile(key+".new", []byte("something else"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(key)
	if _, _, err := loadOrCreateCert(d); err == nil {
		t.Fatal("a certificate without its key was replaced")
	}
}

// A task folder without any record is one the controller was cut off while making: no alarm, and nothing is deleted.
func TestTaskCutOffWhileMadeIsNoDamage(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	dir := filepath.Join(c.tasksDir(), "task_1", "attachments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.loadTasks()
	if len(c.tasks) != 0 || len(c.recoveredList()) != 0 {
		t.Fatalf("tasks %v, notes %v", c.tasks, c.recoveredList())
	}
	if kept, _ := filepath.Glob(filepath.Join(c.tasksDir(), damagedDir, "task_1-*", "attachments", "note.txt")); len(kept) != 1 {
		t.Fatal("what was left of the task is gone")
	}
}
