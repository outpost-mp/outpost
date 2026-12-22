package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// stuckWriter is a client that stops reading: its first Write waits until release is closed.
type stuckWriter struct {
	h       http.Header
	started chan struct{}
	release chan struct{}
	body    []byte
	code    int
}

func (s *stuckWriter) Header() http.Header { return s.h }
func (s *stuckWriter) WriteHeader(c int)   { s.code = c }
func (s *stuckWriter) Write(b []byte) (int, error) {
	select {
	case <-s.started:
	default:
		close(s.started)
	}
	<-s.release
	s.body = append(s.body, b...)
	return len(b), nil
}

// Review CC-2: GET /api/jobs/{id} wrote up to a megabyte of output while holding c.mu, so a client
// that stopped reading held up every request and node message. The write must happen after the unlock.
func TestGetJobWritesAfterUnlock(t *testing.T) {
	c := &Controller{jobs: map[string]*JobRec{"job_1": {ID: "job_1", Status: "running",
		Chunks: []outChunk{{Data: strings.Repeat("x", 1<<20)}}}}}
	w := &stuckWriter{h: http.Header{}, started: make(chan struct{}), release: make(chan struct{})}
	r := httptest.NewRequest("GET", "/api/jobs/job_1", nil)
	r.SetPathValue("id", "job_1")
	done := make(chan struct{})
	go func() { c.handleGetJob(w, r); close(done) }()
	select {
	case <-w.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never wrote")
	}
	free := c.mu.TryLock()
	if free {
		c.mu.Unlock()
	}
	close(w.release)
	<-done
	if !free {
		t.Fatal("c.mu is held while the answer is written to the client")
	}
	var got JobRec
	if err := json.Unmarshal(w.body, &got); err != nil || got.ID != "job_1" || len(got.Chunks) != 1 || len(got.Chunks[0].Data) != 1<<20 {
		t.Fatalf("answer: code %d, %d bytes, %v", w.code, len(w.body), err)
	}

	rec := httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/api/jobs/nope", nil)
	r.SetPathValue("id", "nope")
	c.handleGetJob(rec, r)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "no such job") {
		t.Fatalf("unknown job: %d %s", rec.Code, rec.Body)
	}
}
