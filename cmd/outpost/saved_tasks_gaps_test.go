package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for saved tasks, schedules, chains and event triggers that mutation testing (testing/mutate) showed were
// missing: nothing saved is lost, nothing starts that should not, and what did not start is said.

func newSaved(t *testing.T, m *http.ServeMux, body string) Template {
	t.Helper()
	rec := send(m, "POST", "/api/templates", body, bearer("full"))
	var tpl Template
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &tpl) != nil {
		t.Fatalf("new saved task: %d %s", rec.Code, rec.Body)
	}
	return tpl
}

func savedTask(c *Controller, id string) Template {
	c.mu.Lock()
	defer c.mu.Unlock()
	return *c.templateLocked(id)
}

func waitNotice(t *testing.T, c *Controller, title, text string) {
	t.Helper()
	for range 300 {
		c.nt.mu.Lock()
		ok := slices.ContainsFunc(c.nt.recent, func(n Notification) bool { return n.Title == title && strings.Contains(n.Message, text) })
		c.nt.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("no notification %q with %q", title, text)
}

func TestSavedTasksDamagedFileIsKept(t *testing.T) {
	c, m := headlessMux(t)
	bad := `[{"id":"tpl_1","name":"nightly"`
	if err := os.WriteFile(c.templatesPath(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	c.loadTemplates()
	newSaved(t, m, `{"request":{"prompt":"x","planner":"node:n"}}`)
	if b, _ := os.ReadFile(c.templatesPath() + ".bad"); string(b) != bad {
		t.Errorf("the damaged file was not kept: %q", b)
	}
}

func TestSavedTaskEditsAreSavedAndChecked(t *testing.T) {
	c, m := headlessMux(t)
	c.projects["mine"] = &Project{ID: "mine", Name: "Mine", dir: t.TempDir()}
	tpl := newSaved(t, m, `{"request":{"prompt":"x","planner":"node:n"},"headless":true,"schedule":{"every":"daily","at":"02:00"}}`)
	edit := func(id, body string) (int, string) {
		rec := send(m, "POST", "/api/templates/"+id, body, bearer("full"))
		return rec.Code, rec.Body.String()
	}
	reload := func() Template {
		c.templates = nil
		c.loadTemplates()
		return savedTask(c, tpl.ID)
	}
	if got := reload(); !got.Headless || got.Schedule == nil {
		t.Fatalf("not saved: %+v", got)
	}
	for _, tc := range []struct {
		id, body string
		code     int
		want     string
	}{
		{"tpl_nope", `{"name":"y"}`, 404, "saved task"},
		{tpl.ID, `{"name":`, 400, ""},
		{tpl.ID, `{"request":{"prompt":"x","planner":"node:n","project":"nope"}}`, 404, "project"},
		{tpl.ID, `{"schedule":{"every":"daily","at":"25:00"}}`, 400, ""},
		{tpl.ID, `{"request":{"prompt":"x","planner":"claude"},"schedule":{"every":""}}`, 400, "must plan on a node"}, // still headless
		{tpl.ID, `{"request":{"prompt":"x","planner":"openrouter"},"headless":true,"schedule":{"every":""}}`, 400, "must plan on a node"},
		{tpl.ID, `{"request":{"prompt":"x","planner":"auto_api"},"headless":false}`, 400, "must plan on a node"}, // still scheduled
	} {
		if code, body := edit(tc.id, tc.body); code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s", tc.body, code, body)
		}
	}
	if got := reload(); got.Request.Planner != "node:n" || got.Request.Project != "" || !got.Headless || got.Schedule == nil {
		t.Errorf("a refused edit was kept: %+v", got)
	}
	if code, body := edit(tpl.ID, `{"name":"  ","request":{"prompt":"x2","planner":"node:n","project":"mine"},"schedule":{"every":"monthly","at":"4:05","day":31}}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := reload(); got.Name != "x" || got.Request.Prompt != "x2" || got.Request.Project != "mine" || got.Schedule.Day != 31 || got.Schedule.At != "04:05" {
		t.Errorf("%+v", got)
	}
	// A project that has gone since does not stop other edits of the request.
	delete(c.projects, "mine")
	if code, body := edit(tpl.ID, `{"request":{"prompt":"x3","planner":"node:n","project":"mine"}}`); code != 200 {
		t.Errorf("%d %s", code, body)
	}
	if code, _ := edit(tpl.ID, `{"request":{"prompt":"x","planner":"claude"},"headless":false,"schedule":{"every":""}}`); code != 200 {
		t.Errorf("a saved task that is only started by hand may use a paid planner: %d", code)
	}
	m.HandleFunc("DELETE /api/templates/{id}", c.handleDeleteTemplate)
	if rec := send(m, "DELETE", "/api/templates/tpl_nope", "", nil); rec.Code != 404 {
		t.Errorf("deleting nothing: %d", rec.Code)
	}
	other := newSaved(t, m, `{"request":{"prompt":"other","planner":"node:n"}}`)
	send(m, "DELETE", "/api/templates/"+tpl.ID, "", nil)
	c.templates = nil
	c.loadTemplates()
	if len(c.templates) != 1 || c.templates[0].ID != other.ID {
		t.Errorf("after a delete and a restart: %d saved tasks", len(c.templates))
	}
}

func TestSavedTaskNewRefusals(t *testing.T) {
	c, m := headlessMux(t)
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{`, 400}, {`{"request":{"prompt":" "}}`, 400},
		{`{"request":{"prompt":"x","project":"nope"}}`, 404},
		{`{"request":{"prompt":"x","planner":"claude"},"headless":true}`, 400},
		{`{"request":{"prompt":"x","planner":"node:n"},"schedule":{"every":"sometimes","at":"02:00"}}`, 400},
		{`{"request":{"prompt":"x","planner":"node:n"},"then":"nope"}`, 400},
		{`{"request":{"prompt":"x","planner":"node:n"},"triggers":[{"event":"nope"}]}`, 400},
	} {
		if rec := send(m, "POST", "/api/templates", tc.body, bearer("full")); rec.Code != tc.code || !strings.Contains(rec.Body.String(), "error") {
			t.Errorf("%s: %d %s", tc.body, rec.Code, rec.Body)
		}
	}
	if len(c.templates) != 0 {
		t.Errorf("%d saved tasks after refusals", len(c.templates))
	}
	for i := range maxTemplates - 1 {
		c.templates = append(c.templates, &Template{ID: fmt.Sprint("a", i)}, &Template{ID: fmt.Sprint("b", i), Owner: "someone-else"})
	}
	const one = `{"request":{"prompt":"x","planner":"node:n"}}`
	newSaved(t, m, one)
	if rec := send(m, "POST", "/api/templates", one, bearer("full")); rec.Code != 409 || !strings.Contains(rec.Body.String(), "at most 100") {
		t.Errorf("one too many: %d %s", rec.Code, rec.Body)
	}
}

func TestSchedulesAfterARestart(t *testing.T) {
	c, _ := headlessMux(t)
	now := time.Now()
	ago := func(d time.Duration) *time.Time { x := now.Add(-d); return &x }
	daily := func() *Schedule { return &Schedule{Every: "daily", At: now.Add(3 * time.Hour).Format("15:04")} }
	list := []*Template{
		{ID: "broken", Schedule: &Schedule{Every: "sometimes", At: "02:00"}, NextRun: ago(time.Minute)},
		{ID: "plain", NextRun: ago(time.Minute)},
		{ID: "paused", Schedule: daily(), NextRun: ago(3 * time.Hour), Paused: ago(4 * time.Hour)},
		{ID: "late", Schedule: daily(), NextRun: ago(59 * time.Minute)},
		{ID: "missed", Schedule: daily(), NextRun: ago(61 * time.Minute)},
		{ID: "ahead", Schedule: daily(), NextRun: ago(-3 * time.Hour)},
	}
	b, _ := json.Marshal(list)
	if err := os.WriteFile(c.templatesPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	load := func() map[string]Template {
		c.loadTemplates()
		out := map[string]Template{}
		for _, x := range c.templates {
			out[x.ID] = *x
		}
		return out
	}
	got := load()
	for _, id := range []string{"broken", "plain"} {
		if x := got[id]; x.Schedule != nil || x.NextRun != nil {
			t.Errorf("%s: %+v", id, x)
		}
	}
	if x := got["paused"]; len(x.Runs) != 0 || x.LastNote != "" || !x.NextRun.After(now) {
		t.Errorf("a paused schedule missed something: %+v", x)
	}
	if x := got["late"]; x.lateFrom.IsZero() || len(x.Runs) != 0 {
		t.Errorf("late: %+v", x)
	}
	if x := got["missed"]; !x.lateFrom.IsZero() || len(x.Runs) != 1 || x.Runs[0].Kind != "missed" || !x.Runs[0].At.Equal(*ago(61 * time.Minute)) || !x.NextRun.After(now) {
		t.Errorf("missed: %+v", x)
	}
	if x := got["ahead"]; len(x.Runs) != 0 || !x.lateFrom.IsZero() || !x.NextRun.After(now) {
		t.Errorf("ahead: %+v", x)
	}
	c.settings.SchedulesPaused = true
	if got = load(); len(got["missed"].Runs) != 0 || !got["late"].lateFrom.IsZero() {
		t.Errorf("everything was paused, so nothing was missed: %+v %+v", got["missed"], got["late"])
	}
}

func TestScheduleEdges(t *testing.T) {
	for _, s := range []Schedule{{Every: "daily", At: "x"}, {Every: "weekly", At: "01:00", Weekday: 7}, {Every: "weekly", At: "01:00", Weekday: -1},
		{Every: "days", At: "01:00", Days: []int{-1}}, {Every: "hours", At: "01:00", Hours: -1}, {Every: "monthly", At: "01:00"}, {At: "01:00"}} {
		if (&s).check() == nil {
			t.Errorf("%+v accepted", s)
		}
	}
	for _, s := range []Schedule{{Every: "weekly", At: "01:00"}, {Every: "weekly", At: "01:00", Weekday: 6}, {Every: "days", At: "01:00", Days: []int{6, 0}},
		{Every: "hours", At: "01:00", Hours: 1}, {Every: "hours", At: "01:00", Hours: 12}, {Every: "monthly", At: "01:00", Day: 1}, {Every: "monthly", At: "01:00", Day: 31}} {
		if err := (&s).check(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	day := func(y, mo, d, h, mi int) time.Time { return time.Date(y, time.Month(mo), d, h, mi, 0, 0, time.Local) }
	for _, tc := range []struct {
		s        Schedule
		from, to time.Time
	}{
		{Schedule{Every: "monthly", At: "03:00", Day: 15}, day(2026, 12, 15, 3, 0), day(2027, 1, 15, 3, 0)},
		{Schedule{Every: "monthly", At: "03:10", Day: 30}, day(2028, 2, 1, 0, 0), day(2028, 2, 29, 3, 10)},
		{Schedule{Every: "hours", At: "23:30", Hours: 12}, day(2026, 12, 31, 11, 30), day(2026, 12, 31, 23, 30)},
		{Schedule{Every: "hours", At: "23:30", Hours: 12}, day(2026, 12, 31, 23, 30), day(2027, 1, 1, 11, 30)},
		{Schedule{Every: "hours", At: "00:00", Hours: 1}, day(2026, 11, 3, 22, 59), day(2026, 11, 3, 23, 0)},
		{Schedule{Every: "weekly", At: "03:00", Weekday: 2}, day(2026, 11, 3, 3, 0), day(2026, 11, 10, 3, 0)}, // a Tuesday
	} {
		if got := tc.s.next(tc.from); !got.Equal(tc.to) {
			t.Errorf("%+v from %v: %v", tc.s, tc.from, got)
		}
	}
}

// Every way a due run can end is in the run history, and a run that did not start is told to its owner.
func TestRunDueOutcomes(t *testing.T) {
	c, m := headlessMux(t)
	tpl := newSaved(t, m, `{"request":{"prompt":"x","planner":"node:n"},"schedule":{"every":"daily","at":"02:00"}}`)
	run := func(set func(*Template)) Template {
		t.Helper()
		finishRuns(c, tpl.ID)
		c.mu.Lock()
		x := c.templateLocked(tpl.ID)
		past := time.Now().Add(-time.Minute)
		x.NextRun = &past
		if set != nil {
			set(x)
		}
		c.mu.Unlock()
		c.runDue(time.Now())
		got := savedTask(c, tpl.ID)
		if !got.NextRun.After(time.Now()) || !got.lateFrom.IsZero() {
			t.Errorf("next run %v, late %v", got.NextRun, got.lateFrom)
		}
		return got
	}
	got := run(nil)
	tasks := chainTasks(c, tpl.ID)
	if len(tasks) != 1 || !tasks[0].Unattended || got.LastTask != tasks[0].ID || got.LastRun == nil || got.LastNote != "" || got.Runs[0].Kind != "scheduled" || got.Runs[0].Task != tasks[0].ID || got.Runs[0].Note != "" {
		t.Fatalf("%d tasks, %+v", len(tasks), got)
	}
	got = run(func(x *Template) { x.lateFrom = time.Date(2026, 11, 3, 2, 5, 0, 0, time.Local) })
	if r := got.Runs[0]; r.Kind != "late" || r.Task == "" || !strings.Contains(r.Note, "off or asleep at 02:05") || got.LastNote != r.Note {
		t.Errorf("late: %+v", got)
	}
	last := got.LastTask
	got = run(func(x *Template) { x.Request.Project = "gone" })
	if r := got.Runs[0]; r.Kind != "not_started" || r.Task != "" || r.Note == "" || strings.HasPrefix(r.Note, "Did not start") || !strings.HasPrefix(got.LastNote, "Did not start: ") || got.LastTask != last {
		t.Errorf("not started: %+v", got)
	}
	waitNotice(t, c, "Scheduled task", "Did not start: ")
	n := len(chainTasks(c, tpl.ID))
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin, Disabled: true}}
	got = run(func(x *Template) { x.Request.Project = "" })
	if r := got.Runs[0]; r.Kind != "not_started" || !strings.Contains(r.Note, "disabled") || len(chainTasks(c, tpl.ID)) != n {
		t.Errorf("disabled: %+v", got)
	}
	c.templates = nil
	c.loadTemplates()
	if again := savedTask(c, tpl.ID); len(again.Runs) != 4 || again.LastTask != last || !again.NextRun.Equal(*got.NextRun) {
		t.Errorf("not saved: %+v", again)
	}
}

func TestSavedTaskRunByHand(t *testing.T) {
	c, m := headlessMux(t)
	tpl := newSaved(t, m, `{"request":{"prompt":"x","planner":"node:n"}}`)
	run := func(id string) (int, string) {
		rec := send(m, "POST", "/api/templates/"+id+"/run", "", bearer("full"))
		var v struct{ ID string }
		json.Unmarshal(rec.Body.Bytes(), &v)
		return rec.Code, v.ID
	}
	if code, _ := run("nope"); code != 404 {
		t.Errorf("%d", code)
	}
	if rec := send(m, "GET", "/api/templates/nope/status", "", bearer("full")); rec.Code != 404 {
		t.Errorf("status: %d", rec.Code)
	}
	code, id := run(tpl.ID)
	got := savedTask(c, tpl.ID)
	if tk := c.getTask(id); code != 200 || tk == nil || tk.Unattended || got.LastTask != id || got.Runs[0].Kind != "manual" || got.Runs[0].Task != id {
		t.Errorf("%d %s %+v", code, id, got)
	}
	c.templates[0].Request.Project = "gone"
	if code, _ := run(tpl.ID); code < 400 || len(savedTask(c, tpl.ID).Runs) != 1 {
		t.Errorf("a run that did not start: %d", code)
	}
	c.templates = nil
	c.loadTemplates()
	if len(savedTask(c, tpl.ID).Runs) != 1 {
		t.Error("the run was not saved")
	}
}

func TestSavedTaskViews(t *testing.T) {
	c, _ := headlessMux(t)
	t0 := time.Now().Add(-time.Hour)
	end := t0.Add(90 * time.Second)
	c.tasks["done"] = &Task{ID: "done", Status: "done", Created: t0, Ended: &end}
	c.tasks["busy"] = &Task{ID: "busy", Status: "running", Created: t0}
	c.templates = []*Template{{ID: "2", Name: "beta", LastTask: "gone"}, {ID: "1", Name: "Alpha", LastTask: "done", Runs: []TplRun{{Task: "busy"}, {Task: "done"}, {Task: "gone"}, {Kind: "skipped"}}},
		{ID: "3", Name: "other's", Owner: "u9"}}
	b, err := c.templateViewsJSON(adminID)
	var v []templateView
	if err != nil || json.Unmarshal(b, &v) != nil || len(v) != 2 || v[0].Name != "Alpha" || v[1].Name != "beta" {
		t.Fatalf("%v %s", err, b)
	}
	r := v[0].Runs
	if v[0].LastStatus != "done" || v[1].LastStatus != "" || r[0].Status != "running" || r[0].Seconds < 3599 || r[1].Status != "done" || r[1].Seconds != 90 || r[2].Status != "" || r[3].Status != "" {
		t.Errorf("%s", b)
	}
	c.tasks = nil
	for status, active := range map[string]bool{"done": false, "failed": false, "cancelled": false, "interrupted": false, "awaiting_answers": false,
		"awaiting_approval": false, "paused_cap": false, "planning": true, "running": true, "testing": true} {
		if taskActive(&Task{Status: status}) != active {
			t.Errorf("%s: active %v", status, !active)
		}
	}
}

// What a schedule may not do is spend money, whichever way the planner was picked.
func TestScheduleNeverPaid(t *testing.T) {
	c, _ := headlessMux(t)
	c.projects["paid"] = &Project{ID: "paid", Name: "p", Planner: "openrouter"}
	c.projects["free"] = &Project{ID: "free", Name: "f", Planner: "node:n"}
	for _, tc := range []struct {
		planner, project, def string
		ok                    bool
	}{
		{"node:n", "paid", "claude", true}, {"claude", "free", "node:n", false}, {"openrouter", "", "node:n", false}, {"auto_api", "", "", false}, {"auto", "", "", true},
		{"", "paid", "node:n", false}, {"", "free", "openrouter", true}, {"", "", "openrouter", false}, {"", "", "node:n", true}, {"", "", "", true}, {"", "", "claude", true}, // no key: plans on a node
	} {
		c.settings.DefaultPlanner = tc.def
		err := c.scheduleAllowed(createReq{Prompt: "x", Planner: tc.planner, Project: tc.project}, adminID)
		if (err == nil) != tc.ok {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

// Why a chain stopped is noted on the step that did not start.
func TestChainStopsAreNoted(t *testing.T) {
	c, m := headlessMux(t)
	a := newSaved(t, m, `{"name":"build","request":{"prompt":"a","planner":"node:n"}}`)
	b := newSaved(t, m, `{"request":{"prompt":"b","planner":"node:n"}}`)
	if rec := send(m, "POST", "/api/templates/"+a.ID, `{"then":"`+b.ID+`"}`, bearer("full")); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u1", Name: "sam", Role: roleUser}}
	next := func() *Template { return c.templateLocked(b.ID) }
	end := func(tk *Task) { tk.ID, tk.Template, tk.Status = "t", a.ID, "done"; c.chainNext(tk) }
	for _, tc := range []struct {
		name, note string
		set, undo  func()
		chain      []string
	}{
		{"paused", "schedules are paused", func() { c.settings.SchedulesPaused = true }, func() { c.settings.SchedulesPaused = false }, nil},
		{"ran before", "already ran in this chain", func() {}, func() {}, []string{b.ID, a.ID}},
		{"too long", "after 10 steps", func() {}, func() {}, slices.Repeat([]string{"x"}, maxChainSteps)},
		{"someone else's", "belongs to someone else", func() { next().Owner = "u1" }, func() { next().Owner = adminID }, nil},
		{"disabled", "is disabled", func() { c.users[0].Disabled = true }, func() { c.users[0].Disabled = false }, nil},
		{"cannot start", "Chain: ", func() { next().Request.Project = "gone" }, func() { next().Request.Project = "" }, nil},
	} {
		next().Runs = nil
		tc.set()
		end(&Task{Chain: tc.chain})
		c.templates = nil
		c.loadTemplates() // the note is saved
		tc.undo()
		if r := next().Runs; len(r) != 1 || r[0].Kind != "not_started" || !strings.Contains(r[0].Note, tc.note) || r[0].Task != "" {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
	waitNotice(t, c, "Task chain", "The next step did not start: ")
	if n := len(chainTasks(c, b.ID)); n != 0 {
		t.Fatalf("%d runs of the next step", n)
	}
	// The last step that still fits starts, with the name of the one before it.
	end(&Task{Chain: slices.Repeat([]string{"x"}, maxChainSteps-1)})
	tasks := chainTasks(c, b.ID)
	if r := next(); len(tasks) != 1 || len(tasks[0].Chain) != maxChainSteps || tasks[0].Unattended || r.LastTask != tasks[0].ID || r.LastRun == nil || r.Runs[0].Note != `After "build"` {
		t.Errorf("%d tasks, %+v", len(tasks), r)
	}
	// A next step that was deleted, a task of no saved task, and one still at work start nothing.
	c.templates = c.templates[:1]
	end(&Task{})
	c.chainNext(&Task{Status: "done"})
	if len(c.tasks) != 1 {
		t.Errorf("%d tasks", len(c.tasks))
	}
}

func TestChainRulesForHeadlessAndLength(t *testing.T) {
	c, _ := headlessMux(t)
	for i := range 12 {
		x := &Template{ID: fmt.Sprint("s", i)}
		if i < 11 {
			x.Then = fmt.Sprint("s", i+1)
		}
		c.templates = append(c.templates, x)
	}
	c.templates = append(c.templates, &Template{ID: "quiet", Headless: true})
	if err := c.setThen(&Template{ID: "new", Headless: true}, "quiet", ""); err != nil {
		t.Errorf("headless after headless: %v", err)
	}
	if err := c.setThen(&Template{ID: "new", Headless: true}, "s11", ""); err == nil || !strings.Contains(err.Error(), "headless") {
		t.Errorf("one that asks questions after a headless one: %v", err)
	}
	if err := c.setThen(&Template{ID: "new"}, "s0", ""); err == nil || !strings.Contains(err.Error(), "longer than 10") {
		t.Errorf("a chain of 13: %v", err)
	}
	x := &Template{ID: "new"}
	if err := c.setThen(x, "s8", "always"); err != nil || x.Then != "s8" || x.ThenWhen != "always" {
		t.Errorf("a chain of 5: %v %+v", err, x)
	}
	if err := c.setThen(x, "", ""); err != nil || x.Then != "" || x.ThenWhen != "" {
		t.Errorf("cleared: %v %+v", err, x)
	}
}

func TestTriggerRunsThatDoNotStart(t *testing.T) {
	c, id := triggerSetup(t, Trigger{Event: "node_offline"})
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}}
	now := time.Now()
	fire := func(at time.Time) TplRun {
		finishRuns(c, id)
		c.matchEvent(ctlEvent{Kind: "node_offline", Node: "n", Text: "n went offline"}, at)
		c.matchEvent(ctlEvent{Kind: "node_offline", Node: "n2", Text: "n2 went offline"}, at)
		c.startDueTriggers(at.Add(triggerDebounce))
		if r := tplRuns(c, id); len(r) > 0 {
			return r[0]
		}
		return TplRun{}
	}
	set := func(f func(*Template)) { c.mu.Lock(); f(c.templateLocked(id)); c.mu.Unlock() }
	// More failed starts than the hourly limit do not use it up.
	set(func(x *Template) { x.Request.Project = "gone" })
	for i := range triggerMaxPerHour + 1 {
		if r := fire(now.Add(time.Duration(i) * time.Minute)); r.Kind != "not_started" || !strings.HasPrefix(r.Note, "Did not start after n went offline (and 1 more event): ") {
			t.Fatalf("%d: %+v", i, r)
		}
	}
	waitNotice(t, c, "Triggered task", "Did not start after n went offline")
	set(func(x *Template) { x.Request.Project = "" })
	r := fire(now.Add(10 * time.Minute))
	if x := savedTask(c, id); r.Kind != "event" || r.Task == "" || x.LastTask != r.Task || x.LastRun == nil {
		t.Errorf("%+v", r)
	}
	c.templates = nil
	c.loadTemplates()
	if got := tplRuns(c, id); len(got) == 0 || got[0].Task != r.Task {
		t.Errorf("the run was not saved: %+v", got)
	}
	n := len(chainTasks(c, id))
	c.users[0].Disabled = true // disabled after the event came
	c.trig.pending[id] = &trigPending{due: now, text: "it", count: 1}
	c.startDueTriggers(now)
	if r := tplRuns(c, id)[0]; r.Kind != "not_started" || !strings.Contains(r.Note, "after it: the account") {
		t.Errorf("disabled: %+v", r)
	}
	c.users[0].Disabled = false
	// Paused, without triggers or deleted since the event: nothing starts, and there is nothing to say.
	runs := len(tplRuns(c, id))
	for _, f := range []func(*Template){func(x *Template) { p := now; x.Paused = &p }, func(x *Template) { x.Paused, x.Triggers = nil, nil }, func(x *Template) { x.Triggers = []Trigger{{Event: "node_offline"}}; x.ID = "other" }} {
		set(f)
		c.trig.pending[id] = &trigPending{due: now, text: "it", count: 1}
		c.startDueTriggers(now)
	}
	if len(tplRuns(c, "other")) != runs || len(chainTasks(c, id)) != n || len(c.trig.pending) != 0 {
		t.Error("something started")
	}
}

// Cluster events are for admins, and a file only starts the runs of a person who may still open the project.
func TestTriggerOwnersAtTheTimeOfTheEvent(t *testing.T) {
	c, id := triggerSetup(t, Trigger{Event: "node_online"}, Trigger{Event: "model_failed", Node: "n"}, Trigger{Event: "artifact_added", Project: "p"})
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u1", Name: "sam", Role: roleUser}}
	c.projects["p"] = &Project{ID: "p", Name: "P", Owner: adminID}
	queued := func(owner string, ev ctlEvent) bool {
		c.mu.Lock()
		c.templateLocked(id).Owner = owner
		c.mu.Unlock()
		c.trig.pending = map[string]*trigPending{}
		c.matchEvent(ev, time.Now())
		return c.trig.pending[id] != nil
	}
	for _, tc := range []struct {
		owner string
		ev    ctlEvent
		want  bool
	}{
		{adminID, ctlEvent{Kind: "node_online", Node: "x"}, true}, {"u1", ctlEvent{Kind: "node_online", Node: "x"}, false}, {"gone", ctlEvent{Kind: "node_online"}, false},
		{adminID, ctlEvent{Kind: "model_failed", Node: "n"}, true}, {adminID, ctlEvent{Kind: "model_failed", Node: "x"}, false},
		{adminID, ctlEvent{Kind: "artifact_added", Owner: adminID, Project: "p"}, true}, {"u1", ctlEvent{Kind: "artifact_added", Owner: "u1", Project: "p"}, false},
		{adminID, ctlEvent{Kind: "something else"}, false},
	} {
		if got := queued(tc.owner, tc.ev); got != tc.want {
			t.Errorf("%s %+v: %v", tc.owner, tc.ev, got)
		}
	}
}

func TestTriggerListIsCleaned(t *testing.T) {
	c, id := triggerSetup(t)
	c.projects["p"] = &Project{ID: "p", Name: "P"}
	c.nodes["n"] = &NodeRec{ID: "n"}
	x := savedTask(c, id)
	long := strings.Repeat("a", 100)
	if err := c.setTriggers(&x, []Trigger{{Event: "task_done", Project: " p ", Node: "n", Match: "m"}, {Event: "task_done", Project: "p"}, {Event: "artifact_added", Project: "p", Node: "n", Match: " " + long + " "},
		{Event: "node_offline", Project: "p", Node: " n ", Match: "m"}, {Event: "task_failed"}}); err != nil {
		t.Fatal(err)
	}
	want := []Trigger{{Event: "task_done", Project: "p"}, {Event: "artifact_added", Project: "p", Match: long}, {Event: "node_offline", Node: "n"}, {Event: "task_failed"}}
	if !slices.Equal(x.Triggers, want) {
		t.Errorf("%+v", x.Triggers)
	}
	if err := c.setTriggers(&x, []Trigger{want[2], want[2], want[0]}); err != nil || !slices.Equal(x.Triggers, []Trigger{want[2], want[0]}) {
		t.Errorf("%v %+v", err, x.Triggers)
	}
	for _, bad := range []Trigger{{Event: "artifact_added", Project: "p", Match: long + "a"}, {Event: "artifact_added", Project: "p", Match: "a\nb"}, {Event: "task_done", Project: "gone"}} {
		if err := c.setTriggers(&x, []Trigger{bad}); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	x.Request.Planner = "claude"
	if err := c.setTriggers(&x, want[:1]); err == nil {
		t.Error("a paid planner got a trigger")
	}
	if len(x.Triggers) != 2 {
		t.Errorf("a refused list was kept: %+v", x.Triggers)
	}
}

func TestTaskEventsSayWhatHappened(t *testing.T) {
	c := &Controller{}
	c.trig.init()
	ev := func(tk *Task) ctlEvent {
		c.fireTaskEvent(tk)
		select {
		case e := <-c.trig.ch:
			return e
		default:
			return ctlEvent{}
		}
	}
	if e := ev(&Task{Status: "done", Title: "Dice", Owner: "u", ProjectID: "p", Template: "t"}); e.Kind != "task_done" || e.Text != `"Dice" finished` || e.Owner != "u" || e.Project != "p" || !slices.Equal(e.Origin, []string{"t"}) {
		t.Errorf("%+v", e)
	}
	if e := ev(&Task{Status: "failed", Title: " ", Template: "t", Chain: []string{"a", "t"}}); e.Kind != "task_failed" || e.Text != `"a task" failed` || len(e.Origin) != 2 {
		t.Errorf("%+v", e)
	}
	if e := ev(&Task{Status: "cancelled"}); e.Kind != "" {
		t.Errorf("%+v", e)
	}
	for want, saved := range map[string][]string{"a file": nil, "a.csv": {"a.csv"}, "a.csv and 2 more": {"a.csv", "b", "c"}} {
		if got := firstUploadName(saved); got != want {
			t.Errorf("%v: %q", saved, got)
		}
	}
}

// An unattended run may last four hours, counted from the current run and not from when the task was made.
func TestUnattendedRunsEnd(t *testing.T) {
	c, _ := headlessMux(t)
	now := time.Now()
	stopped := map[string]bool{}
	mk := func(id, status string, unattended bool, created, started time.Duration) {
		tk := &Task{ID: id, Status: status, Unattended: unattended, Created: now.Add(-created), dir: t.TempDir()}
		if started > 0 {
			tk.runStarted = now.Add(-started)
		}
		tk.cancel = func() { stopped[id] = true }
		c.tasks[id] = tk
	}
	mk("over", "running", true, 5*time.Hour, 0)
	mk("resumed", "running", true, 50*time.Hour, time.Hour)
	mk("resumed long ago", "running", true, 50*time.Hour, 5*time.Hour)
	mk("exactly", "running", true, unattendedMaxRun, 0)
	mk("attended", "running", false, 50*time.Hour, 0)
	mk("done", "done", true, 50*time.Hour, 0)
	c.stopOverlongUnattended(now)
	for id, tk := range c.tasks {
		want := id == "over" || id == "resumed long ago"
		if stopped[id] != want || (tk.Status == "failed") != want {
			t.Errorf("%s: stopped %v, %s", id, stopped[id], tk.Status)
		}
	}
	c.mu.Lock() // a failed run still tells its triggers and its next step in the background
	defer c.mu.Unlock()
	c.tasks = map[string]*Task{}
}
