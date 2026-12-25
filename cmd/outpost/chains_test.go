package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func chainTasks(c *Controller, tpl string) []*Task {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*Task
	for _, tk := range c.tasks {
		if tk.Template == tpl {
			out = append(out, tk)
		}
	}
	return out
}

func TestSavedTaskChainRules(t *testing.T) {
	c, m := headlessMux(t)
	mk := func(prompt string) Template {
		rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"`+prompt+`","planner":"node:n"}}`, bearer("full"))
		var tpl Template
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tpl) != nil {
			t.Fatalf("new saved task %d %s", rec.Code, rec.Body)
		}
		return tpl
	}
	a, b, d := mk("build"), mk("review"), mk("changelog")
	edit := func(id, body string) int { return send(m, "POST", "/api/templates/"+id, body, bearer("full")).Code }
	if edit(a.ID, `{"then":"`+a.ID+`"}`) != 400 {
		t.Fatal("a saved task cannot follow itself")
	}
	if edit(a.ID, `{"then":"tpl_nope"}`) != 400 {
		t.Fatal("unknown next step accepted")
	}
	if edit(a.ID, `{"then":"`+b.ID+`","then_when":"sometimes"}`) != 400 {
		t.Fatal("bad then_when accepted")
	}
	if edit(a.ID, `{"then":"`+b.ID+`"}`) != 200 || edit(b.ID, `{"then":"`+d.ID+`","then_when":"always"}`) != 200 {
		t.Fatal("a valid chain was refused")
	}
	if edit(d.ID, `{"then":"`+a.ID+`"}`) != 400 {
		t.Fatal("a circular chain was accepted")
	}
	c.mu.Lock()
	ta, tb := c.templateLocked(a.ID), c.templateLocked(b.ID)
	if ta.Then != b.ID || ta.ThenWhen != "passed" || tb.ThenWhen != "always" {
		t.Fatalf("stored %q %q %q", ta.Then, ta.ThenWhen, tb.ThenWhen)
	}
	c.mu.Unlock()
	if edit(a.ID, `{"then":""}`) != 200 {
		t.Fatal("clearing the chain failed")
	}
	// Another person's saved task is not a valid next step.
	c.mu.Lock()
	c.templateLocked(d.ID).Owner = "someone-else"
	c.mu.Unlock()
	if edit(b.ID, `{"then":"`+d.ID+`"}`) != 400 {
		t.Fatal("a chain reached into someone else's saved task")
	}
}

func TestChainStartsNextStepAndStops(t *testing.T) {
	c, m := headlessMux(t)
	mk := func(prompt string) Template {
		rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"`+prompt+`","planner":"node:n"}}`, bearer("full"))
		var tpl Template
		json.Unmarshal(rec.Body.Bytes(), &tpl)
		return tpl
	}
	a, b := mk("build"), mk("review")
	send(m, "POST", "/api/templates/"+a.ID, `{"then":"`+b.ID+`"}`, bearer("full"))
	run := func() *Task { // a task of saved task a, ended as asked
		rec := send(m, "POST", "/api/templates/"+a.ID+"/run", "", bearer("full"))
		var r struct{ ID string }
		json.Unmarshal(rec.Body.Bytes(), &r)
		tk := c.getTask(r.ID)
		if tk == nil {
			t.Fatalf("run %d %s", rec.Code, rec.Body)
		}
		return tk
	}
	end := func(tk *Task, status, tests string, declined bool) {
		tk.mu.Lock()
		tk.Status, tk.TestStatus, tk.Declined = status, tests, declined
		tk.mu.Unlock()
		c.chainNext(tk)
	}
	// Tests failing: "passed" does not go on.
	end(run(), "done", "failing", false)
	if n := len(chainTasks(c, b.ID)); n != 0 {
		t.Fatalf("started after failing tests: %d", n)
	}
	// A skipped command stops it and leaves a note.
	end(run(), "done", "passed", true)
	if n := len(chainTasks(c, b.ID)); n != 0 {
		t.Fatalf("started after a declined command: %d", n)
	}
	c.mu.Lock()
	note := c.templateLocked(b.ID).Runs[0].Note
	c.mu.Unlock()
	if !strings.Contains(note, "not approved") {
		t.Fatalf("no note about the skipped command: %q", note)
	}
	// Done with passing tests starts the next step in the same chain.
	end(run(), "done", "passed", false)
	next := chainTasks(c, b.ID)
	if len(next) != 1 || len(next[0].Chain) != 2 || next[0].Chain[0] != a.ID || next[0].Chain[1] != b.ID {
		t.Fatalf("next step %+v", next)
	}
	c.mu.Lock()
	r0 := c.templateLocked(b.ID).Runs[0]
	c.mu.Unlock()
	if r0.Kind != "chain" || r0.Task != next[0].ID {
		t.Fatalf("run history %+v", r0)
	}
	// A task that already ran b in its chain does not start b again (a loop guard on top of the save-time check).
	c.mu.Lock()
	c.templateLocked(b.ID).Then = a.ID // forced: the API would have refused it
	c.mu.Unlock()
	end(next[0], "done", "passed", false)
	if n := len(chainTasks(c, a.ID)); n != 3 { // the three manual runs only
		t.Fatalf("the chain looped back: %d tasks of the first saved task", n)
	}
	// "always" goes on after a failure; cancelled never does.
	c.mu.Lock()
	c.templateLocked(b.ID).Then = ""
	c.templateLocked(a.ID).ThenWhen = "always"
	c.mu.Unlock()
	before := len(chainTasks(c, b.ID))
	end(run(), "cancelled", "", false)
	if len(chainTasks(c, b.ID)) != before {
		t.Fatal("a cancelled task started the next step")
	}
	end(run(), "failed", "", false)
	if len(chainTasks(c, b.ID)) != before+1 {
		t.Fatal("always did not go on after a failure")
	}
}

func TestChainStopsAfterTenSteps(t *testing.T) {
	c, m := headlessMux(t)
	rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"x","planner":"node:n"}}`, bearer("full"))
	var a Template
	json.Unmarshal(rec.Body.Bytes(), &a)
	rec = send(m, "POST", "/api/templates", `{"request":{"prompt":"y","planner":"node:n"}}`, bearer("full"))
	var b Template
	json.Unmarshal(rec.Body.Bytes(), &b)
	send(m, "POST", "/api/templates/"+a.ID, `{"then":"`+b.ID+`"}`, bearer("full"))
	tk := &Task{ID: "task_long", Template: a.ID, Status: "done", Chain: []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", a.ID}}
	c.chainNext(tk)
	if n := len(chainTasks(c, b.ID)); n != 0 {
		t.Fatalf("the 11th step started: %d", n)
	}
}

// A chain that was held back only by failing tests goes on once when a CI fix makes them pass, and the triggers and
// everything else that followed the round's first end do not come again.
func TestChainGoesOnWhenACIFixMakesTheTestsPass(t *testing.T) {
	c, m := headlessMux(t)
	mk := func(prompt string) Template {
		rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"`+prompt+`","planner":"node:n"}}`, bearer("full"))
		var tpl Template
		json.Unmarshal(rec.Body.Bytes(), &tpl)
		return tpl
	}
	a, b := mk("build"), mk("review")
	send(m, "POST", "/api/templates/"+a.ID, `{"then":"`+b.ID+`"}`, bearer("full"))
	c.trig.init() // nothing takes the events off the queue here
	tk := &Task{ID: "t1", dir: t.TempDir(), Round: 1, Template: a.ID, Plan: &Plan{Title: "x"}}
	os.MkdirAll(tk.repoDir(), 0o755)
	c.tasks[tk.ID] = tk
	end := func(tests string, fix int) {
		tk.mu.Lock()
		tk.Status, tk.TestStatus, tk.CIFixRun = "fixing", tests, fix
		tk.mu.Unlock()
		c.finishTask(tk)
	}
	held := func() int {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		return tk.ChainHeld
	}
	end("failing", 0)
	waitFor(t, func() bool { return held() == 1 && len(c.trig.ch) == 1 })
	for _, still := range []string{"failing", "skipped"} {
		end(still, 1)
		time.Sleep(200 * time.Millisecond) // it would start in the background
		if n := len(chainTasks(c, b.ID)); n != 0 || held() != 1 {
			t.Fatalf("a fix that ended with tests %s: started %d times, held %d", still, n, held())
		}
	}
	end("passed", 1)
	waitFor(t, func() bool { return len(chainTasks(c, b.ID)) == 1 })
	end("passed", 1)
	time.Sleep(200 * time.Millisecond)
	if n, ev := len(chainTasks(c, b.ID)), len(c.trig.ch); n != 1 || ev != 1 || held() != 0 {
		t.Errorf("the next saved task started %d times, %d events for triggers, held %d", n, ev, held())
	}

	// The mark is for its own round only.
	tk.mu.Lock()
	tk.ChainHeld, tk.Round = 1, 2
	tk.mu.Unlock()
	end("passed", 2)
	time.Sleep(200 * time.Millisecond)
	if n := len(chainTasks(c, b.ID)); n != 1 {
		t.Errorf("another round's mark started the next saved task: %d", n)
	}
}

// What follows a scheduled run never reaches a paid planner. When it is not Headless itself, its plan waits for its owner,
// who is told.
func TestChainAfterAScheduledRunSpendsNothingAndAsks(t *testing.T) {
	for _, tc := range []struct {
		planner    string
		unattended bool // the first run
		starts     bool
	}{{"claude", true, false}, {"claude", false, true}, {"node:n", true, true}, {"node:n", false, true}} {
		cl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
		t.Cleanup(cl.Close)
		t.Setenv("OUTPOST_ANTHROPIC_URL", cl.URL)
		c, m := headlessMux(t)
		c.settings.AnthropicKeyEnc, _ = c.encrypt("k")
		c.settings.DefaultCapUSD = 5
		wait := c.inferStub
		c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
			if b, _ := json.Marshal(spec); !strings.Contains(string(b), "review-it") {
				return wait(ctx, node, spec)
			}
			return &InferenceOutput{Text: `{"title":"R","summary":"s","subtasks":[{"id":"t1","title":"a","instructions":"write it","files":["a.txt"]}]}`}, nil
		}
		mk := func(body string) (tpl Template) {
			rec := send(m, "POST", "/api/templates", body, bearer("full"))
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tpl) != nil {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			return tpl
		}
		b := mk(`{"request":{"prompt":"review-it","planner":"` + tc.planner + `"}}`)
		a := mk(`{"request":{"prompt":"build","planner":"node:n"},"schedule":{"every":"daily","at":"02:30"},"then":"` + b.ID + `"}`)
		if tc.unattended {
			c.mu.Lock()
			at := time.Now().Add(-time.Minute)
			c.templateLocked(a.ID).NextRun = &at
			c.mu.Unlock()
			c.runDue(time.Now())
		} else {
			send(m, "POST", "/api/templates/"+a.ID+"/run", "", bearer("full"))
		}
		first := chainTasks(c, a.ID)
		if len(first) != 1 || first[0].Unattended != tc.unattended {
			t.Fatalf("setup: %d", len(first))
		}
		first[0].mu.Lock()
		cancel, done := first[0].cancel, first[0].done
		first[0].mu.Unlock()
		cancel() // it holds the node's only slot
		<-done
		first[0].mu.Lock()
		first[0].Status, first[0].TestStatus = "done", "passed"
		first[0].mu.Unlock()
		c.chainNext(first[0])
		next := chainTasks(c, b.ID)
		if (len(next) == 1) != tc.starts || len(next) == 1 && next[0].Unattended {
			t.Errorf("%+v: %d started", tc, len(next))
		}
		if tc.starts && tc.planner != "claude" {
			waitFor(t, func() bool {
				c.nt.mu.Lock()
				defer c.nt.mu.Unlock()
				return slices.ContainsFunc(c.nt.recent, func(n Notification) bool { return n.Event == "plan" && n.TaskID == next[0].ID })
			})
			next[0].mu.Lock()
			if next[0].Status != "awaiting_approval" || next[0].Approved != nil {
				t.Errorf("%+v: the plan did not wait: %s", tc, next[0].Status)
			}
			next[0].mu.Unlock()
		}
		if !tc.starts {
			c.mu.Lock()
			runs := c.templateLocked(b.ID).Runs
			if len(runs) != 1 || runs[0].Kind != "not_started" || !strings.Contains(runs[0].Note, "planner on your nodes") {
				t.Errorf("the history does not say why: %+v", runs)
			}
			c.mu.Unlock()
		}
	}
}

// Headless cannot be ticked or unticked so that a headless saved task is followed by one that is not.
func TestHeadlessRuleHoldsWhenTheMarkChanges(t *testing.T) {
	_, m := headlessMux(t)
	mk := func(rest string) (tpl Template) {
		rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"x","planner":"node:n"}`+rest+`}`, bearer("full"))
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tpl) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return tpl
	}
	edit := func(id, body string, want int) {
		t.Helper()
		if rec := send(m, "POST", "/api/templates/"+id, body, bearer("full")); rec.Code != want {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	b := mk("")
	a := mk(`,"then":"` + b.ID + `"`)
	edit(a.ID, `{"headless":true}`, 400)
	edit(b.ID, `{"headless":true}`, 200)
	edit(a.ID, `{"headless":true}`, 200)
	edit(b.ID, `{"headless":false}`, 400)
	edit(b.ID, `{"headless":true,"name":"still"}`, 200)
	edit(a.ID, `{"headless":false}`, 200)
	edit(b.ID, `{"headless":false}`, 200)
	edit(a.ID, `{"headless":true,"then":""}`, 200)
}

// A saved task with a long request can be edited as it could be saved.
func TestLongSavedTaskCanBeEdited(t *testing.T) {
	_, m := headlessMux(t)
	body := `{"request":{"prompt":"` + strings.Repeat("x", 70000) + `","planner":"node:n"}}`
	rec := send(m, "POST", "/api/templates", body, bearer("full"))
	var a Template
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &a) != nil {
		t.Fatal(rec.Code)
	}
	if rec := send(m, "POST", "/api/templates/"+a.ID, body, bearer("full")); rec.Code != 200 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// A run stopped at the time limit is a failed one: it says why, tells its owner, and "always" goes on.
func TestRunStoppedAtTheLimitEndsAsAFailure(t *testing.T) {
	c, m := headlessMux(t)
	mk := func(rest string) (tpl Template) {
		rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"x","planner":"node:n"},"headless":true`+rest+`}`, bearer("full"))
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tpl) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return tpl
	}
	b := mk("")
	a := mk(`,"then":"` + b.ID + `","then_when":"always"`)
	send(m, "POST", "/api/templates/"+a.ID+"/run", "", bearer("full"))
	tk := chainTasks(c, a.ID)[0]
	c.stopOverlongUnattended(time.Now().Add(unattendedMaxRun + time.Minute))
	tk.mu.Lock()
	last := tk.Messages[len(tk.Messages)-1]
	if tk.Status != "failed" || !strings.Contains(tk.Error, "4 hours") || last.Kind != "error" {
		t.Errorf("%s, error %q, last message %+v", tk.Status, tk.Error, last)
	}
	tk.mu.Unlock()
	waitFor(t, func() bool { return len(chainTasks(c, b.ID)) == 1 })
	waitFor(t, func() bool {
		c.nt.mu.Lock()
		defer c.nt.mu.Unlock()
		return len(c.nt.recent) > 0
	})
}
