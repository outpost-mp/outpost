package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// The port chosen for llama-server is another program's, and that program answers "ready" before llama-server has
// noticed that it cannot listen there. The load used to end as ready on that answer; llama-server was then started
// again with another port, and nobody looked at it again: the model stayed "loading" until someone unloaded it.

// loadOnTakenPort loads a model while the first port chosen belongs to other, and returns that port.
func loadOnTakenPort(t *testing.T, s *startNode, other http.Handler) int {
	t.Helper()
	srv := httptest.NewServer(other)
	t.Cleanup(srv.Close)
	taken := srv.Listener.Addr().(*net.TCPAddr).Port
	var asked atomic.Int32
	s.pickPort = func() (int, error) {
		if asked.Add(1) == 1 {
			return taken, nil
		}
		return freePort()
	}
	e, _ := s.llama.stopIf(s.llama.begin())
	if err := s.llama.startAndWait(s.rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", "model.load", e); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.llama.stop() })
	return taken
}

// A program that does not turn away a request without a key is not ours: the load waits for its own server, so it
// never ends on the other program's port. One says yes to everything, the other knows /health only.
func TestLoadIsNotReadyOnAnotherProgramsAnswer(t *testing.T) {
	for name, other := range map[string]http.HandlerFunc{
		"yes to all": func(w http.ResponseWriter, r *http.Request) {},
		"health only": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/health" {
				w.WriteHeader(http.StatusNotFound)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStartNode(t)
			taken := loadOnTakenPort(t, s, other)
			s.llama.mu.Lock()
			port, ready := s.llama.port, s.llama.ready
			s.llama.mu.Unlock()
			if port == taken || !ready {
				t.Errorf("the load ended with port %d (the other program has %d), ready %v", port, taken, ready)
			}
		})
	}
}

// The other program is a model server with a key of its own, so nothing tells it from ours until ours ends. The
// server started in its place must become ready without a load waiting for it.
func TestServerStartedAgainAfterReadyBecomesReady(t *testing.T) {
	s := newStartNode(t)
	taken := loadOnTakenPort(t, s, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	deadline := time.Now().Add(15 * time.Second)
	for {
		s.llama.mu.Lock()
		port, ready, running := s.llama.port, s.llama.ready, s.llama.cmd != nil
		s.llama.mu.Unlock()
		if running && ready && port != taken {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server started again never became ready: port %d (taken %d), running %v, ready %v", port, taken, running, ready)
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.crashes != 0 {
		t.Errorf("counted as a crash: %s", s.lastCrash)
	}
}
