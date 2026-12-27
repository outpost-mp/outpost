package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/platform"
)

// slowFirst makes the first call of f wait until open is closed; entered is closed when it has begun.
func slowFirst() (f func(), entered, open chan struct{}) {
	entered, open = make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	return func() {
		if calls.Add(1) == 1 {
			close(entered)
			<-open
		}
	}, entered, open
}

func putModel(t *testing.T, n *Node, name string) {
	t.Helper()
	dir := filepath.Join(n.modelsDir(), name)
	b, _ := json.Marshal(modelManifest{Name: name, Files: []ModelFile{{Path: "m.gguf", SHA256: "00", Bytes: 4}}})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// inTurn runs older, which stops halfway, then newer, and lets older go on when newer is through or waits for it.
func inTurn(older, newer func(), entered, open chan struct{}) {
	a, b := make(chan struct{}), make(chan struct{})
	go func() { defer close(a); older() }()
	<-entered
	go func() { defer close(b); newer() }()
	select {
	case <-b:
	case <-time.After(time.Second):
	}
	close(open)
	<-a
	<-b
}

// Two reports of what the node has, built at the same time: the one that is sent last must be the one that is right. A
// report that was begun before a model's copy ended could arrive after the one that names the model, and the controller
// then did not know of the model until something else changed on the node.
func TestLastHelloUpdateIsTheNewest(t *testing.T) {
	n, got := listeningNode(t)
	slow, entered, open := slowFirst()
	setSleepSys(t, func(s *sleepSys) { s.support = func() (bool, string) { slow(); return false, "" } }) // asked after the models are listed
	inTurn(n.resendHello, func() { putModel(t, n, "coder"); n.resendHello() }, entered, open)
	var last Hello
	for i := 0; i < 2; {
		if env := <-got; env.Type == "node.hello_update" {
			i++
			last = Hello{}
			if err := json.Unmarshal(env.Body, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(last.Models) != 1 {
		t.Errorf("the last report names %d models, the node has 1", len(last.Models))
	}
}

// A model whose copy ends while the node connects again: the first message of the connection was built without it, and
// the report about it found no connection yet.
func TestNewsWhileConnectingIsNotLost(t *testing.T) {
	r := newMailRig(t)
	slow, entered, open := slowFirst()
	setSleepSys(t, func(s *sleepSys) { s.support = func() (bool, string) { slow(); return false, "" } })
	go inTurn(func() {}, func() { putModel(t, r.n, "coder"); r.n.resendHello() }, entered, open)
	r.run(t)
	models := func() int {
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		return len(r.c.nodes["n1"].Hello.Models)
	}
	for end := time.Now().Add(3 * time.Second); models() == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	if models() != 1 {
		t.Error("the controller does not know of the model that arrived while the node connected")
	}
}

// The same for two heartbeats: one that was begun earlier must not have the last word on what the node is doing.
func TestLastHeartbeatIsTheNewest(t *testing.T) {
	n, got := listeningNode(t)
	slow, entered, open := slowFirst()
	n.rest.read = func() platform.Power { slow(); return platform.Power{} } // a program on a Mac; read after the running jobs
	n.jobs = map[string]context.CancelFunc{"j1": func() {}}
	inTurn(n.pushHeartbeat, func() {
		n.mu.Lock()
		delete(n.jobs, "j1")
		n.mu.Unlock()
		n.pushHeartbeat()
	}, entered, open)
	_ = n.send("end", struct{}{})
	last := Heartbeat{RunningJobs: []string{"no heartbeat at all"}}
	for env := <-got; env.Type != "end"; env = <-got {
		if env.Type == "node.heartbeat" {
			last = Heartbeat{}
			if err := json.Unmarshal(env.Body, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(last.RunningJobs) != 0 {
		t.Errorf("the last heartbeat still names %v", last.RunningJobs)
	}
}
