package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStateStreamPushesChanges(t *testing.T) {
	old := statePushEvery
	statePushEvery = 20 * time.Millisecond
	defer func() { statePushEvery = old }()
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, conns: map[string]*nodeConn{}, lastHB: map[string]*Heartbeat{},
		lastSeen: map[string]time.Time{}, jobs: map[string]*JobRec{}, releases: map[string]*Release{}, updates: map[string]*UpdateStatus{},
		tasks: map[string]*Task{}, projects: map[string]*Project{}, models: map[string]*ModelRec{}}
	srv := httptest.NewServer(http.HandlerFunc(c.handleStateEvents))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	if !res.Uncompressed { // Go's client asks for gzip and unpacks it: each event must arrive whole, flushed
		t.Fatal("the stream is not compressed for a client that takes gzip")
	}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	next := func() string {
		for sc.Scan() {
			if l := sc.Text(); strings.HasPrefix(l, "data: ") {
				return l
			}
		}
		t.Fatal("stream ended")
		return ""
	}
	first := next()
	if !strings.Contains(first, `"state"`) || !strings.Contains(first, `"tasks"`) {
		t.Fatalf("first payload %.200s", first)
	}
	c.mu.Lock()
	c.nodes["n1"] = &NodeRec{ID: "n1", Name: "gpu-box"}
	c.mu.Unlock()
	second := next()
	if !strings.Contains(second, "gpu-box") {
		t.Fatalf("change not pushed: %.300s", second)
	}
	if strings.Contains(second, `"tasks"`) || strings.Contains(second, `"projects"`) {
		t.Fatalf("unchanged task list or projects sent again: %.300s", second)
	}
	// A new browser notification is announced, so tabs know to fetch it.
	c.nt.mu.Lock()
	c.nt.seq++
	c.nt.recent = append(c.nt.recent, Notification{ID: c.nt.seq}) // the viewer's own: the counter is per person
	c.nt.mu.Unlock()
	if third := next(); !strings.Contains(third, `"notify_last":1`) {
		t.Fatalf("notification not announced: %.300s", third)
	}
	// Nothing changes: nothing more is sent for a while (only pings every 20 s).
	got := make(chan string, 16)
	go func() { // ends with the request
		for sc.Scan() {
			select {
			case got <- sc.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	for idle := time.After(200 * time.Millisecond); ; {
		select {
		case l := <-got:
			if l != "" { // the empty line that ends the event before
				t.Fatalf("something was sent while nothing changed: %.100q", l)
			}
			continue
		case <-idle:
		}
		break
	}
}

// A payload leaves out what the tab already has.
func TestStatePayloadLeavesOutUnchangedParts(t *testing.T) {
	lists := func(tasks string) map[string][]byte {
		return map[string][]byte{"tasks": []byte(tasks), "projects": []byte(`[]`), "groups": []byte(`[]`), "chats": []byte(`[{"id":"c1"}]`)}
	}
	state := func(a string) map[string][]byte { return map[string][]byte{"a": []byte(a), "b": []byte(`2`)} }
	node := func(id, cpu string) statePiece {
		return statePiece{id, []byte(`{"id":"` + id + `","cpu":` + cpu + `}`)}
	}
	p := &stateParts{state: state(`1`), nodes: []statePiece{node("n1", "5"), node("n2", "6")}, lists: lists(`[{"id":"t1"}]`), notifyLast: 3}
	check := func(what string, p, sent *stateParts, patch bool, want string) {
		t.Helper()
		got := string(p.payload(sent, patch))
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("%s: not JSON", what)
		}
	}
	const all = `"state":{"a":1,"b":2,"nodes":[{"id":"n1","cpu":5},{"id":"n2","cpu":6}]}`
	first := `{` + all + `,"tasks":[{"id":"t1"}],"projects":[],"groups":[],"chats":[{"id":"c1"}],"notify_last":3}`
	check("first", p, nil, false, first)
	check("first, of a page that takes changes", p, nil, true, first)
	check("unchanged, an older page", p, p, false, `{`+all+`,"notify_last":3}`)
	check("unchanged", p, p, true, `{"patch":{},"notify_last":3}`)
	check("a list", &stateParts{state: p.state, nodes: p.nodes, lists: lists(`[{"id":"t2"}]`), notifyLast: 3}, p, true, `{"patch":{},"tasks":[{"id":"t2"}],"notify_last":3}`)
	check("a node reported", &stateParts{state: p.state, nodes: []statePiece{p.nodes[0], node("n2", "7")}, lists: p.lists, notifyLast: 3}, p, true,
		`{"patch":{"nodes":[{"id":"n2","cpu":7}]},"notify_last":3}`)
	check("a part, a node gone, a node new", &stateParts{state: state(`9`), nodes: []statePiece{node("n3", "1"), p.nodes[1]}, lists: p.lists, notifyLast: 4}, p, true,
		`{"patch":{"a":9,"nodes":[{"id":"n3","cpu":1}],"node_ids":["n3","n2"]},"notify_last":4}`)
	check("all nodes gone", &stateParts{state: p.state, lists: p.lists, notifyLast: 3}, p, true, `{"patch":{"node_ids":[]},"notify_last":3}`)
	check("another set of parts, as when a role changes", &stateParts{state: map[string][]byte{"b": []byte(`2`)}, lists: p.lists, notifyLast: 3}, p, true, `{"state":{"b":2,"nodes":[]},"notify_last":3}`)
}

// The pieces make up exactly what /api/state answers, for an admin and for a user.
func TestStatePiecesAreTheState(t *testing.T) {
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "one", Added: time.Unix(1, 0)}, "n2": {ID: "n2", Name: "two <&>", Added: time.Unix(2, 0)}}
	for _, u := range []*User{{ID: "a", Role: roleAdmin}, {ID: "b", Role: roleUser}} {
		var got struct{ State map[string]any }
		var want map[string]any
		if err := json.Unmarshal(c.stateParts(u).payload(nil, true), &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(c.stateJSON(u), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.State, want) {
			t.Errorf("%s: the pushed state differs from /api/state:\n%v\n%v", u.Role, got.State, want)
		}
	}
}

// While nothing changes, two builds must be the same, also when names are equal: a list whose order changes by chance is
// sent again every second to every open page.
func TestStatePartsAreStable(t *testing.T) {
	c := fuzzNodeController(t)
	at := time.Unix(1700000000, 0)
	c.nodes, c.projects, c.tasks, c.chats = map[string]*NodeRec{}, map[string]*Project{}, map[string]*Task{}, map[string]*Chat{}
	for i := range 12 {
		id := fmt.Sprint(i)
		c.nodes["n"+id] = &NodeRec{ID: "n" + id, Added: at}
		c.projects["p"+id] = &Project{ID: "p" + id, Name: "Same name", Created: at}
		c.tasks["t"+id] = &Task{ID: "t" + id, Status: "done", Created: at, Ended: &at}
		c.chats["c"+id] = &Chat{ID: "c" + id, Updated: at}
	}
	u := &User{ID: adminID, Role: roleAdmin}
	first := c.stateParts(u)
	for range 20 {
		p := c.statePartsAfter(u, first)
		if !p.equal(first) {
			t.Fatalf("the same state came out in another order: %.600s", p.payload(first, true))
		}
	}
	later := at.Add(time.Minute) // an end that moves changes the list, although the task's record is the same one
	c.tasks["t3"].Ended = &later
	if p := c.statePartsAfter(u, first); p.equal(first) {
		t.Fatal("a task that ended at another time counts as unchanged")
	}
}

// A tab in the background gets changes seldom, but a notification at once; a tab in front beside it is not slowed down.
func TestQuietTabWaits(t *testing.T) {
	oldPush, oldQuiet := statePushEvery, stateQuietEvery
	statePushEvery, stateQuietEvery = 10*time.Millisecond, time.Hour
	defer func() { statePushEvery, stateQuietEvery = oldPush, oldQuiet }()
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{}
	u := &User{ID: adminID, Role: roleAdmin}
	quiet, end1 := c.stateHub.subscribeAs(c, &stateSub{user: u, patch: true, quiet: true})
	defer end1()
	takePayload(t, quiet)
	front, end2 := c.stateHub.subscribeAs(c, &stateSub{user: u, patch: true})
	defer end2()
	takePayload(t, front)
	c.mu.Lock()
	c.nodes["n1"] = &NodeRec{ID: "n1", Name: "newcomer"}
	c.mu.Unlock()
	if p := takePayload(t, front); !strings.Contains(p, "newcomer") {
		t.Fatalf("the tab in front got %.300s", p)
	}
	select {
	case p := <-quiet:
		t.Fatalf("the tab in the background got a change at once: %.300s", p)
	case <-time.After(100 * time.Millisecond):
	}
	c.nt.mu.Lock()
	c.nt.seq++
	c.nt.recent = append(c.nt.recent, Notification{ID: c.nt.seq})
	c.nt.mu.Unlock()
	if p := takePayload(t, quiet); !strings.Contains(p, `"notify_last":1`) || !strings.Contains(p, "newcomer") {
		t.Fatalf("a notification came without what had changed: %.300s", p)
	}
}

// While nothing changes, a tab in the background is looked after every stateQuietEvery, not at every push.
func TestQuietTabWaitsAlsoWhenNothingChanges(t *testing.T) {
	oldPush, oldQuiet := statePushEvery, stateQuietEvery
	statePushEvery, stateQuietEvery = 5*time.Millisecond, 50*time.Millisecond
	defer func() { statePushEvery, stateQuietEvery = oldPush, oldQuiet }()
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{}
	s := &stateSub{user: &User{ID: adminID, Role: roleAdmin}, patch: true, quiet: true}
	ch, end := c.stateHub.subscribeAs(c, s)
	defer end()
	takePayload(t, ch)
	first := s.lookedAt
	for i := 0; i < 400; i++ {
		time.Sleep(5 * time.Millisecond)
		c.stateHub.mu.Lock()
		at := s.lookedAt
		c.stateHub.mu.Unlock()
		if at.After(first) {
			return
		}
	}
	t.Fatal("the tab stays due once its time has come, so the state is built again at every push")
}

// The model list a page already has is not sent again, whatever a compressing proxy did to its tag.
func TestAnswerIsNotSentTwice(t *testing.T) {
	ask := func(tag string, v any) *httptest.ResponseRecorder {
		r, w := httptest.NewRequest("GET", "/api/models", nil), httptest.NewRecorder()
		r.Header.Set("If-None-Match", tag)
		writeJSONIfNew(w, r, v)
		return w
	}
	first := ask("", map[string]int{"a": 1})
	tag := first.Header().Get("ETag")
	if first.Code != 200 || tag == "" || !strings.Contains(first.Body.String(), `{"a":1}`) {
		t.Fatalf("first answer: %d %q %s", first.Code, tag, first.Body)
	}
	for _, have := range []string{tag, "W/" + tag} {
		if w := ask(have, map[string]int{"a": 1}); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
			t.Errorf("the same answer with %s: %d, %d bytes", have, w.Code, w.Body.Len())
		}
	}
	if w := ask(tag, map[string]int{"a": 2}); w.Code != 200 || !strings.Contains(w.Body.String(), `{"a":2}`) {
		t.Errorf("a changed answer: %d %s", w.Code, w.Body)
	}
}
