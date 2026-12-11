package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTriggerValidation(t *testing.T) {
	c, m := headlessMux(t)
	c.projects["p1"] = &Project{ID: "p1", Name: "Data", dir: t.TempDir()}
	rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"sum it","planner":"node:n"}}`, bearer("full"))
	var tpl Template
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tpl) != nil {
		t.Fatalf("new saved task %d %s", rec.Code, rec.Body)
	}
	edit := func(body string) (int, string) {
		r := send(m, "POST", "/api/templates/"+tpl.ID, body, bearer("full"))
		return r.Code, r.Body.String()
	}
	bad := []string{
		`{"triggers":[{"event":"whenever"}]}`,
		`{"triggers":[{"event":"artifact_added"}]}`,
		`{"triggers":[{"event":"artifact_added","project":"nope"}]}`,
		`{"triggers":[{"event":"artifact_added","project":"p1","match":"[x"}]}`,
		`{"triggers":[{"event":"node_offline","node":"no-such-node"}]}`,
		`{"triggers":[{"event":"task_done"},{"event":"task_failed"},{"event":"node_online"},{"event":"node_offline"},{"event":"model_failed"},{"event":"artifact_added","project":"p1"}]}`,
	}
	for _, b := range bad {
		if code, body := edit(b); code != 400 {
			t.Errorf("%s accepted: %d %s", b, code, body)
		}
	}
	if code, body := edit(`{"triggers":[{"event":"task_failed","node":"x","match":"y"},{"event":"artifact_added","project":"p1","match":"*.csv"},{"event":"node_offline"}]}`); code != 200 {
		t.Fatalf("valid triggers refused: %d %s", code, body)
	}
	c.mu.Lock()
	got := append([]Trigger(nil), c.templateLocked(tpl.ID).Triggers...)
	c.mu.Unlock()
	if len(got) != 3 || got[0] != (Trigger{Event: "task_failed"}) || got[1].Match != "*.csv" || got[1].Project != "p1" {
		t.Fatalf("stored %+v", got)
	}
	// A paid planner cannot run on its own.
	if code, _ := edit(`{"request":{"prompt":"sum it","planner":"claude"}}`); code != 400 {
		t.Fatal("a triggered saved task was switched to a paid planner")
	}
	// Node and model events are for admins.
	c.mu.Lock()
	c.templateLocked(tpl.ID).Owner = "plain-user"
	c.mu.Unlock()
	if code, _ := edit(`{"triggers":[{"event":"node_offline"}]}`); code == 200 {
		t.Fatal("a plain user's saved task got a node trigger")
	}
	if code, body := edit(`{"triggers":[]}`); code != 200 {
		t.Fatalf("clearing failed: %d %s", code, body)
	}
}

// triggerSetup makes saved task tpl (owned by the admin) with the given triggers, stored directly.
func triggerSetup(t *testing.T, trs ...Trigger) (*Controller, string) {
	c, m := headlessMux(t)
	rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"react","planner":"node:n"}}`, bearer("full"))
	var tpl Template
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tpl) != nil {
		t.Fatalf("new saved task %d %s", rec.Code, rec.Body)
	}
	c.mu.Lock()
	c.templateLocked(tpl.ID).Triggers = trs
	c.mu.Unlock()
	c.trig.init()
	return c, tpl.ID
}

func tplRuns(c *Controller, id string) []TplRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]TplRun(nil), c.templateLocked(id).Runs...)
}

// finishRuns marks every run of the saved task as ended, so the next event may start one.
func finishRuns(c *Controller, id string) {
	for _, tk := range chainTasks(c, id) {
		tk.mu.Lock()
		if tk.cancel != nil {
			tk.cancel()
		}
		tk.Status = "done"
		tk.mu.Unlock()
	}
}

func TestTriggerDebounceStartsOneRun(t *testing.T) {
	c, id := triggerSetup(t, Trigger{Event: "task_failed"})
	now := time.Now()
	for i := 0; i < 3; i++ {
		c.matchEvent(ctlEvent{Kind: "task_failed", Owner: "", Text: `"x" failed`}, now.Add(time.Duration(i)*time.Second))
	}
	c.matchEvent(ctlEvent{Kind: "task_done", Text: "other"}, now) // another event: no match
	c.startDueTriggers(now.Add(10 * time.Second))
	if n := len(chainTasks(c, id)); n != 0 {
		t.Fatalf("started before the debounce ended: %d", n)
	}
	c.startDueTriggers(now.Add(triggerDebounce + time.Second))
	tasks := chainTasks(c, id)
	if len(tasks) != 1 {
		t.Fatalf("want one run for three events, got %d", len(tasks))
	}
	tk := tasks[0]
	tk.mu.Lock()
	unattended, chain := tk.Unattended, tk.Chain
	tk.mu.Unlock()
	if !unattended || len(chain) != 1 || chain[0] != id {
		t.Fatalf("triggered run unattended=%v chain=%v", unattended, chain)
	}
	r := tplRuns(c, id)[0]
	if r.Kind != "event" || r.Task != tk.ID || !strings.Contains(r.Note, "2 more events") {
		t.Fatalf("run %+v", r)
	}
	// While that run works, a new event is skipped with a note.
	c.matchEvent(ctlEvent{Kind: "task_failed", Text: "again"}, now.Add(time.Minute))
	c.startDueTriggers(now.Add(2 * time.Minute))
	if len(chainTasks(c, id)) != 1 || tplRuns(c, id)[0].Kind != "skipped" {
		t.Fatalf("a second run started while the first worked: %+v", tplRuns(c, id)[0])
	}
}

func TestTriggerLoopAndOwnerGuards(t *testing.T) {
	c, id := triggerSetup(t, Trigger{Event: "task_done"})
	now := time.Now()
	// An event from a task whose chain already ran this saved task (its own run, or A -> B -> A).
	c.matchEvent(ctlEvent{Kind: "task_done", Origin: []string{"tpl_other", id}}, now)
	// An event from a chain that is already 10 steps long.
	long := make([]string, maxChainSteps)
	for i := range long {
		long[i] = "tpl_x"
	}
	c.matchEvent(ctlEvent{Kind: "task_done", Origin: long}, now)
	// Someone else's task.
	c.matchEvent(ctlEvent{Kind: "task_done", Owner: "someone-else"}, now)
	c.startDueTriggers(now.Add(time.Hour))
	if n := len(chainTasks(c, id)); n != 0 {
		t.Fatalf("a guarded event started %d runs", n)
	}
	// A chain from another saved task goes on, and the run carries its history.
	c.matchEvent(ctlEvent{Kind: "task_done", Origin: []string{"tpl_a"}}, now)
	c.startDueTriggers(now.Add(time.Hour))
	tasks := chainTasks(c, id)
	if len(tasks) != 1 {
		t.Fatalf("want one run, got %d", len(tasks))
	}
	tasks[0].mu.Lock()
	chain := tasks[0].Chain
	tasks[0].mu.Unlock()
	if len(chain) != 2 || chain[0] != "tpl_a" || chain[1] != id {
		t.Fatalf("chain %v", chain)
	}
	// That run ending fires its own event, which must not start the saved task again.
	finishRuns(c, id)
	c.fireTaskEvent(tasks[0])
	for len(c.trig.ch) > 0 {
		ev := <-c.trig.ch
		if ev.Kind == "task_done" && len(ev.Origin) == 2 && ev.Origin[1] == id {
			c.matchEvent(ev, now.Add(2*time.Hour))
		}
	}
	c.startDueTriggers(now.Add(3 * time.Hour))
	if n := len(chainTasks(c, id)); n != 1 {
		t.Fatalf("a saved task restarted itself from its own run: %d runs", n)
	}
}

func TestTriggerRateLimitAndPause(t *testing.T) {
	c, id := triggerSetup(t, Trigger{Event: "node_offline", Node: ""})
	now := time.Now()
	fire := func(at time.Time) {
		finishRuns(c, id)
		c.matchEvent(ctlEvent{Kind: "node_offline", Node: "n", Text: "n went offline"}, at)
		c.startDueTriggers(at.Add(triggerDebounce))
	}
	for i := 0; i < triggerMaxPerHour+1; i++ {
		fire(now.Add(time.Duration(i) * time.Minute))
	}
	if n := len(chainTasks(c, id)); n != triggerMaxPerHour {
		t.Fatalf("want %d runs in an hour, got %d", triggerMaxPerHour, n)
	}
	if r := tplRuns(c, id)[0]; r.Kind != "skipped" || !strings.Contains(r.Note, "an hour") {
		t.Fatalf("no rate-limit note: %+v", r)
	}
	// An hour later it may run again.
	fire(now.Add(2 * time.Hour))
	if n := len(chainTasks(c, id)); n != triggerMaxPerHour+1 {
		t.Fatalf("still limited after an hour: %d", n)
	}
	// Pause all: noted, nothing starts.
	c.mu.Lock()
	c.settings.SchedulesPaused = true
	c.mu.Unlock()
	fire(now.Add(4 * time.Hour))
	if n := len(chainTasks(c, id)); n != triggerMaxPerHour+1 || !strings.Contains(tplRuns(c, id)[0].Note, "paused") {
		t.Fatalf("ran while everything was paused: %d %+v", n, tplRuns(c, id)[0])
	}
	// A paused saved task does not even queue the event.
	c.mu.Lock()
	c.settings.SchedulesPaused = false
	p := time.Now()
	c.templateLocked(id).Paused = &p
	c.mu.Unlock()
	c.matchEvent(ctlEvent{Kind: "node_offline", Node: "n"}, now.Add(5*time.Hour))
	c.trig.mu.Lock()
	queued := len(c.trig.pending)
	c.trig.mu.Unlock()
	if queued != 0 {
		t.Fatal("a paused saved task queued a run")
	}
}

func TestTriggerArtifactMatch(t *testing.T) {
	cases := []struct {
		tr    Trigger
		paths []string
		want  bool
	}{
		{Trigger{Event: "artifact_added", Project: "p"}, []string{"a.txt"}, true},
		{Trigger{Event: "artifact_added", Project: "q"}, []string{"a.txt"}, false},
		{Trigger{Event: "artifact_added", Project: "p", Match: "*.csv"}, []string{"in/a.txt", "in/b.csv"}, true},
		{Trigger{Event: "artifact_added", Project: "p", Match: "*.csv"}, []string{"a.txt"}, false},
		{Trigger{Event: "artifact_added", Project: "p", Match: "in/*.csv"}, []string{"in/b.csv"}, true},
	}
	for i, tc := range cases {
		if got := tc.tr.eventMatches(ctlEvent{Kind: "artifact_added", Project: "p", Paths: tc.paths}); got != tc.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
	if (Trigger{Event: "node_online", Node: "a"}).eventMatches(ctlEvent{Kind: "node_online", Node: "b"}) {
		t.Error("a node trigger fired for another node")
	}
	if !(Trigger{Event: "task_done", Project: "p"}).eventMatches(ctlEvent{Kind: "task_done", Project: "p"}) ||
		(Trigger{Event: "task_done", Project: "p"}).eventMatches(ctlEvent{Kind: "task_done", Project: "q"}) {
		t.Error("project filter on task events")
	}
}

func TestFireEventNeverBlocks(t *testing.T) {
	c := &Controller{}
	done := make(chan struct{})
	go func() {
		for i := 0; i < triggerQueue*2; i++ {
			c.fireEvent(ctlEvent{Kind: "task_done"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("fireEvent blocked on a full queue")
	}
}

func TestTriggerReviewFixes(t *testing.T) {
	c, m := headlessMux(t)
	c.projects["p1"] = &Project{ID: "p1", Name: "Data", dir: t.TempDir()}
	rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"sum it","planner":"node:n"}}`, bearer("full"))
	var tpl Template
	json.Unmarshal(rec.Body.Bytes(), &tpl)
	// A stored trigger whose project has gone is kept when sent back unchanged; a new one for it is refused.
	c.mu.Lock()
	c.templateLocked(tpl.ID).Triggers = []Trigger{{Event: "artifact_added", Project: "gone"}}
	c.mu.Unlock()
	if r := send(m, "POST", "/api/templates/"+tpl.ID, `{"name":"renamed","triggers":[{"event":"artifact_added","project":"gone"}]}`, bearer("full")); r.Code != 200 {
		t.Fatalf("an unchanged stored trigger blocked the edit: %d %s", r.Code, r.Body)
	}
	if r := send(m, "POST", "/api/templates/"+tpl.ID, `{"triggers":[{"event":"artifact_added","project":"gone","match":"*.csv"}]}`, bearer("full")); r.Code != 400 {
		t.Fatal("a new trigger for a missing project was accepted")
	}
	// An edit does not erase a run recorded while it was being checked.
	c.mu.Lock()
	c.templateLocked(tpl.ID).Runs = []TplRun{{Kind: "event", Task: "task_x"}}
	c.mu.Unlock()
	send(m, "POST", "/api/templates/"+tpl.ID, `{"name":"again"}`, bearer("full"))
	if r := tplRuns(c, tpl.ID); len(r) != 1 || r[0].Task != "task_x" {
		t.Fatalf("runs lost: %+v", r)
	}
	// Someone else's upload to a project the owner can open starts nothing; the owner's own does.
	c.mu.Lock()
	c.templateLocked(tpl.ID).Triggers = []Trigger{{Event: "artifact_added", Project: "p1"}}
	c.mu.Unlock()
	c.trig.init()
	now := time.Now()
	c.matchEvent(ctlEvent{Kind: "artifact_added", Owner: "someone-else", Project: "p1", Paths: []string{"a.csv"}}, now)
	c.trig.mu.Lock()
	n := len(c.trig.pending)
	c.trig.mu.Unlock()
	if n != 0 {
		t.Fatal("another person's upload queued the owner's run")
	}
	c.matchEvent(ctlEvent{Kind: "artifact_added", Owner: tpl.Owner, Project: "p1", Paths: []string{"a.csv"}}, now)
	c.trig.mu.Lock()
	n = len(c.trig.pending)
	c.trig.mu.Unlock()
	if n != 1 {
		t.Fatal("the owner's own upload did not queue a run")
	}
}
