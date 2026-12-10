package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func eventsController(t *testing.T) *Controller {
	t.Helper()
	return &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"a": {ID: "a"}}, conns: map[string]*nodeConn{}}
}

func getEvents(t *testing.T, c *Controller, id string) (int, []nodeEvent) {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/nodes/"+id+"/events", nil)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	c.handleNodeEvents(w, r)
	var v struct {
		Events []nodeEvent `json:"events"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return w.Code, v.Events
}

func TestNodeEventsCapAgeClipAndOrder(t *testing.T) {
	c := eventsController(t)
	e := c.nodeEventsStore()
	e.mu.Lock()
	e.events["a"] = []nodeEvent{{T: time.Now().Add(-40 * 24 * time.Hour), Kind: "old"}}
	e.mu.Unlock()
	for i := 0; i < nodeEventsMax+20; i++ {
		c.recordNodeEvent("a", "load", "m", strings.Repeat("x", 1000))
	}
	code, list := getEvents(t, c, "a")
	if code != 200 || len(list) != nodeEventsMax {
		t.Fatalf("code %d, %d events", code, len(list))
	}
	for _, ev := range list {
		if ev.Kind == "old" {
			t.Fatal("an event older than 30 days was kept")
		}
		if len(ev.Error) > nodeEventsErrMax+10 {
			t.Fatalf("error not clipped: %d bytes", len(ev.Error))
		}
	}
	if list[0].T.Before(list[len(list)-1].T) {
		t.Fatal("newest should come first")
	}
}

func TestNodeEventsSavedAndForgotten(t *testing.T) {
	asyncStateWrites = false
	c := eventsController(t)
	c.recordNodeEvent("a", "restart", "Restart", "")
	c2 := &Controller{dataDir: c.dataDir, nodes: c.nodes}
	if _, list := getEvents(t, c2, "a"); len(list) != 1 || list[0].Kind != "restart" {
		t.Fatalf("not reloaded: %+v", list)
	}
	c2.forgetNodeEvents("a")
	c3 := &Controller{dataDir: c.dataDir, nodes: c.nodes}
	if _, list := getEvents(t, c3, "a"); len(list) != 0 {
		t.Fatalf("not forgotten: %+v", list)
	}
	if code, _ := getEvents(t, c, "nope"); code != 404 {
		t.Fatalf("unknown node: %d", code)
	}
}

func TestOpStatusRecordsLoadAndFailure(t *testing.T) {
	c := eventsController(t)
	c.nodeOps = map[string]*nodeOpView{}
	c.mu.Lock()
	c.recordNodeOpLocked("a", OpStatus{Op: "model.load", Target: "m1", State: "failed", Error: "out of memory"})
	c.recordNodeOpLocked("a", OpStatus{Op: "model.load", Target: "m1", State: "failed", Error: "out of memory"}) // repeat: one event
	c.recordNodeOpLocked("a", OpStatus{Op: "model.load", Target: "m1", State: "ready"})
	c.mu.Unlock()
	_, list := getEvents(t, c, "a")
	if len(list) != 2 || list[0].Kind != "load" || list[1].Kind != "load_failed" || list[1].Error != "out of memory" {
		t.Fatalf("got %+v", list)
	}
}

func TestUpdateSelected(t *testing.T) {
	c := eventsController(t)
	c.nodes["off"] = &NodeRec{ID: "off", Hello: &Hello{OS: "linux", Arch: "amd64", AgentVersion: "1.0.0"}}
	c.nodes["cur"] = &NodeRec{ID: "cur", Hello: &Hello{OS: "linux", Arch: "amd64", AgentVersion: "9.9.9"}}
	c.conns["cur"] = &nodeConn{}
	c.releases = map[string]*Release{platformKey("linux", "amd64"): {Version: "2.0.0", Platform: platformKey("linux", "amd64")}}
	post := func(body string) (int, string) {
		w := httptest.NewRecorder()
		c.handleUpdateSelected(w, httptest.NewRequest("POST", "/api/nodes/update", strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	if code, _ := post(`{"ids":[]}`); code != 400 {
		t.Fatalf("empty: %d", code)
	}
	code, body := post(`{"ids":["off","cur","ghost","off"]}`)
	if code != 409 || !strings.Contains(body, "offline") || !strings.Contains(body, "up to date") || !strings.Contains(body, "no such node") {
		t.Fatalf("%d %s", code, body)
	}
	c.rollout = &rolloutState{State: "canary", Started: time.Now()}
	c.conns["off"] = &nodeConn{}
	if code, body := post(`{"ids":["off"]}`); code != 409 || !strings.Contains(body, "already") {
		t.Fatalf("while rolling: %d %s", code, body)
	}
}
