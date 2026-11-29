package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Changing the instructions or the planner leaves a notice for the conversation; other edits and no-op saves do not.
func TestProjectEventsOnUpdate(t *testing.T) {
	c := testController(t)
	p := testProjectIn(t, c, "proj_ev", "ev")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/projects/{id}", c.handleUpdateProject)
	post := func(body string) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/projects/proj_ev", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("update %s: %d %s", body, w.Code, w.Body)
		}
	}
	post(`{"pinned":true}`)
	post(`{"instructions":"use pytest"}`)
	post(`{"instructions":"use pytest"}`) // unchanged: no second notice
	post(`{"planner":"local"}`)
	ev := p.projectEventsCopy()
	if len(ev) != 2 || ev[0].Kind != "instructions" || ev[1].Kind != "planner" || !strings.Contains(ev[1].Text, "local") {
		t.Fatalf("events = %+v", ev)
	}
	for i := 0; i < maxProjectEvents+5; i++ {
		c.projectEvent(p, "upload", "Uploaded 1 file")
	}
	if n := len(p.projectEventsCopy()); n != maxProjectEvents {
		t.Fatalf("kept %d notices, want %d", n, maxProjectEvents)
	}
}
