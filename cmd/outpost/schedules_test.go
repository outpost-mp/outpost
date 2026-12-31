package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func at(day, h, m int) time.Time { return time.Date(2026, 11, day, h, m, 0, 0, time.Local) } // Nov 1 2026 is a Sunday

func TestWorkHours(t *testing.T) {
	var none *WorkHours
	if !none.open(at(2, 3, 0)) {
		t.Fatal("no hours = always open")
	}
	night := &WorkHours{From: "22:00", To: "7:00", Days: []int{5}} // Friday night into Saturday
	if err := night.check(); err != nil || night.To != "07:00" {
		t.Fatal(err, night.To)
	}
	cases := []struct {
		t    time.Time
		want bool
	}{
		{at(6, 21, 59), false}, // Friday before
		{at(6, 22, 0), true},
		{at(7, 6, 59), true}, // Saturday morning belongs to Friday's window
		{at(7, 7, 0), false},
		{at(7, 23, 0), false}, // Saturday night: not a listed day
		{at(5, 23, 0), false}, // Thursday
	}
	for _, c := range cases {
		if got := night.open(c.t); got != c.want {
			t.Errorf("%v: got %v", c.t, got)
		}
	}
	day := &WorkHours{From: "09:00", To: "17:30"}
	if !day.open(at(3, 12, 0)) || day.open(at(3, 17, 30)) || day.open(at(3, 8, 0)) {
		t.Fatal("daytime window")
	}
	for _, bad := range []WorkHours{{From: "25:00", To: "07:00"}, {From: "09:00", To: "09:00"}, {From: "09:00", To: "10:00", Days: []int{7}}} {
		if bad.check() == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	all := &WorkHours{From: "1:00", To: "2:00", Days: []int{0, 1, 2, 3, 4, 5, 6, 6}}
	if all.check(); all.Days != nil {
		t.Fatal("seven days should mean every day")
	}
}

func TestWorkerNodesRespectHoursAndLabels(t *testing.T) {
	closed := &WorkHours{From: "00:00", To: "00:01", Days: []int{(int(time.Now().Weekday()) + 3) % 7}}
	c := &Controller{
		lives:     withConns(hbLives(map[string]*Heartbeat{"a": {InferenceRdy: true, LoadedModel: "m"}, "b": {InferenceRdy: true, LoadedModel: "m"}, "c": {InferenceRdy: true, LoadedModel: "m"}}), map[string]*nodeConn{"a": {}, "b": {}, "c": {}}),
		nodes:     map[string]*NodeRec{"a": {ID: "a", Labels: []string{"gpu"}}, "b": {ID: "b", Labels: []string{"gpu"}, Hours: closed}, "c": {ID: "c"}},
		pipelines: map[string]*pipeline{}, models: map[string]*ModelRec{}}
	if w := c.workerNodes(); len(w) != 2 {
		t.Fatalf("off-hours node should be left out: %v", w)
	}
	if w := c.taskWorkers(&Task{NodeLabel: "gpu"}); len(w) != 1 || w[0] != "a" {
		t.Fatalf("label filter: %v", w)
	}
	if s := c.nodeSettingsLocked(c.nodes["b"]); s.IdleUnloadS != int(minIdleUnload/time.Second) {
		t.Fatalf("off hours should unload soon, got %ds", s.IdleUnloadS)
	}
	if got := normLabels([]string{" GPU ", "gpu", "Office PC", "", "x!y"}); strings.Join(got, ",") != "gpu,office-pc,xy" {
		t.Fatalf("labels %v", got)
	}
}

func TestWakeOnLAN(t *testing.T) {
	p, err := magicPacket("aa:bb:cc:dd:ee:ff")
	if err != nil || len(p) != 102 || p[0] != 0xFF || p[6] != 0xAA || p[101] != 0xFF || p[96] != 0xAA {
		t.Fatalf("packet %x %v", p, err)
	}
	if _, err := magicPacket("nope"); err == nil {
		t.Fatal("bad MAC accepted")
	}
	if got := wakeTargets("192.0.2.17:51000"); len(got) != 2 || got[1] != "192.0.2.255:9" {
		t.Fatalf("targets %v", got)
	}
	var mu sync.Mutex
	var sent []string
	old := sendWake
	sendWake = func(target string, pkt []byte) error { mu.Lock(); sent = append(sent, target); mu.Unlock(); return nil }
	defer func() { sendWake = old }()
	c := &Controller{lives: withConns(nil, map[string]*nodeConn{"on": {}}),
		nodes: map[string]*NodeRec{
			"off":   {ID: "off", LastAddr: "192.0.2.17:5000", Hello: &Hello{MACs: []string{"aa:bb:cc:dd:ee:ff"}}, Labels: []string{"gpu"}},
			"other": {ID: "other", Hello: &Hello{MACs: []string{"aa:bb:cc:dd:ee:00"}}},
			"nomac": {ID: "nomac", Hello: &Hello{}},
			"on":    {ID: "on", Hello: &Hello{MACs: []string{"aa:bb:cc:dd:ee:01"}}}}}
	if err := c.wakeNode("on"); err == nil {
		t.Fatal("online node woken")
	}
	if err := c.wakeNode("nomac"); err == nil || !strings.Contains(err.Error(), "network card") {
		t.Fatalf("no MAC: %v", err)
	}
	c.wakeForWork("gpu", time.Time{}, nil) // setting off: nothing
	if len(sent) != 0 {
		t.Fatal("woke with the setting off")
	}
	c.settings.WakeForWork = true
	c.wakeForWork("gpu", time.Time{}, nil)
	if len(sent) != 2 { // only "off" (labelled), to both targets
		t.Fatalf("sent %v", sent)
	}
	c.wakeForWork("gpu", time.Time{}, nil) // within wakeEvery: not again
	if len(sent) != 2 {
		t.Fatalf("woke twice: %v", sent)
	}
}

func TestScheduleNext(t *testing.T) {
	d := &Schedule{Every: "daily", At: "2:30"}
	if err := d.check(); err != nil || d.At != "02:30" {
		t.Fatal(err)
	}
	if got := d.next(at(3, 1, 0)); !got.Equal(at(3, 2, 30)) {
		t.Fatalf("daily same day %v", got)
	}
	if got := d.next(at(3, 2, 30)); !got.Equal(at(4, 2, 30)) {
		t.Fatalf("daily next day %v", got)
	}
	w := &Schedule{Every: "weekly", At: "23:00", Weekday: 1}  // Monday
	if got := w.next(at(3, 9, 0)); !got.Equal(at(9, 23, 0)) { // Tue the 3rd -> Mon the 9th
		t.Fatalf("weekly %v", got)
	}
	if (&Schedule{Every: "hourly", At: "01:00"}).check() == nil {
		t.Fatal("hourly accepted")
	}

	// Every 6 hours from 02:15: 02:15, 08:15, 14:15, 20:15.
	h := &Schedule{Every: "hours", At: "02:15", Hours: 6, Day: 9}
	if err := h.check(); err != nil || h.Day != 0 {
		t.Fatalf("hours check %v %+v", err, h)
	}
	if got := h.next(at(3, 1, 0)); !got.Equal(at(3, 2, 15)) {
		t.Fatalf("hours first %v", got)
	}
	if got := h.next(at(3, 9, 0)); !got.Equal(at(3, 14, 15)) {
		t.Fatalf("hours middle %v", got)
	}
	if got := h.next(at(3, 20, 15)); !got.Equal(at(4, 2, 15)) {
		t.Fatalf("hours wraps %v", got)
	}
	for _, bad := range []int{0, 5, 7, 24} {
		if (&Schedule{Every: "hours", At: "00:00", Hours: bad}).check() == nil {
			t.Fatalf("every %d hours accepted", bad)
		}
	}

	// Chosen days: Monday to Friday at 07:00. The 3rd is a Tuesday.
	wd := &Schedule{Every: "days", At: "07:00", Days: []int{5, 1, 2, 3, 4, 3}}
	if err := wd.check(); err != nil || len(wd.Days) != 5 || wd.Days[0] != 1 {
		t.Fatalf("days check %v %+v", err, wd)
	}
	if got := wd.next(at(6, 8, 0)); !got.Equal(at(9, 7, 0)) { // Fri after 07:00 -> Mon
		t.Fatalf("days skips weekend %v", got)
	}
	if (&Schedule{Every: "days", At: "07:00"}).check() == nil || (&Schedule{Every: "days", At: "07:00", Days: []int{7}}).check() == nil {
		t.Fatal("bad days accepted")
	}

	// Monthly on the 31st: the last day in shorter months.
	mo := &Schedule{Every: "monthly", At: "03:00", Day: 31}
	if err := mo.check(); err != nil {
		t.Fatal(err)
	}
	feb := time.Date(2026, 2, 10, 12, 0, 0, 0, time.Local)
	if got := mo.next(feb); !got.Equal(time.Date(2026, 2, 28, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("monthly short month %v", got)
	}
	if got := mo.next(time.Date(2026, 2, 28, 3, 0, 0, 0, time.Local)); !got.Equal(time.Date(2026, 3, 31, 3, 0, 0, 0, time.Local)) {
		t.Fatalf("monthly next %v", got)
	}
	if (&Schedule{Every: "monthly", At: "03:00", Day: 32}).check() == nil {
		t.Fatal("day 32 accepted")
	}
}

// A run missed by under an hour while the controller was off starts when it
// is back and says so; an older one is skipped and noted.
func TestScheduleCatchUp(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	recent, old := now.Add(-20*time.Minute), now.Add(-3*time.Hour)
	list := []*Template{
		{ID: "a", Name: "recent", Request: createReq{Prompt: "x", Planner: "node:n1"}, Schedule: &Schedule{Every: "daily", At: "02:00"}, NextRun: &recent},
		{ID: "b", Name: "old", Request: createReq{Prompt: "y", Planner: "node:n1"}, Schedule: &Schedule{Every: "daily", At: "02:00"}, NextRun: &old},
	}
	b, _ := json.Marshal(list)
	if err := os.WriteFile(filepath.Join(dir, "templates.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Controller{dataDir: dir, tasks: map[string]*Task{}, projects: map[string]*Project{}}
	c.loadTemplates()
	a, o := c.templates[0], c.templates[1]
	if !a.NextRun.Equal(recent) || a.lateFrom.IsZero() {
		t.Fatalf("recent miss not kept for catch-up: %+v", a)
	}
	if !o.NextRun.After(now) || !strings.Contains(o.LastNote, "Missed the run") {
		t.Fatalf("old miss: %+v", o)
	}
	// runDue picks the caught-up run; createTask fails here (no nodes), but the
	// late marker is spent and the next run is in the future.
	c.runDue(time.Now())
	if !a.lateFrom.IsZero() || !a.NextRun.After(now) {
		t.Fatalf("after runDue: %+v", a)
	}
}

func TestTemplatesAndSchedules(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, projects: map[string]*Project{}}
	c.settings.DefaultPlanner = "claude"
	m := http.NewServeMux()
	m.HandleFunc("POST /api/templates", c.handleNewTemplate)
	m.HandleFunc("POST /api/templates/{id}", c.handleEditTemplate)
	m.HandleFunc("DELETE /api/templates/{id}", c.handleDeleteTemplate)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	// Without a Claude key the stock default plans on a node, so a schedule is fine.
	if rec := do("POST", "/api/templates", `{"request":{"prompt":"bump deps"},"schedule":{"every":"daily","at":"02:00"}}`); rec.Code != 200 {
		t.Fatalf("default planner without a key: %d %s", rec.Code, rec.Body)
	} else {
		var made struct{ ID string }
		json.Unmarshal(rec.Body.Bytes(), &made)
		do("DELETE", "/api/templates/"+made.ID, "")
	}
	// An explicit Claude planner: a schedule is refused, a plain saved task is fine.
	if rec := do("POST", "/api/templates", `{"request":{"prompt":"bump deps","planner":"claude"},"schedule":{"every":"daily","at":"02:00"}}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "must plan on a node") {
		t.Fatalf("cloud schedule: %d %s", rec.Code, rec.Body)
	}
	rec := do("POST", "/api/templates", `{"request":{"prompt":"bump deps\nand run tests","node_label":"GPU"}}`)
	var tpl Template
	json.Unmarshal(rec.Body.Bytes(), &tpl)
	if rec.Code != 200 || tpl.Name != "bump deps" || tpl.Request.NodeLabel != "gpu" || tpl.Schedule != nil {
		t.Fatalf("new %d %s", rec.Code, rec.Body)
	}
	c.settings.DefaultPlanner = "node:n1"
	if rec := do("POST", "/api/templates/"+tpl.ID, `{"schedule":{"every":"weekly","at":"03:00","weekday":6}}`); rec.Code != 200 {
		t.Fatalf("schedule %d %s", rec.Code, rec.Body)
	}
	// Saved, and loaded again with a future next run.
	c2 := &Controller{dataDir: c.dataDir}
	c2.loadTemplates()
	if len(c2.templates) != 1 || c2.templates[0].NextRun == nil || !c2.templates[0].NextRun.After(time.Now()) || c2.templates[0].NextRun.Weekday() != time.Saturday {
		t.Fatalf("loaded %+v", c2.templates)
	}
	// A due run whose previous task is still going is skipped and noted.
	c.tasks["t0"] = &Task{ID: "t0", Status: "running"}
	c.mu.Lock()
	past := time.Now().Add(-time.Minute)
	c.templates[0].NextRun, c.templates[0].LastTask = &past, "t0"
	c.mu.Unlock()
	c.runDue(time.Now())
	if tp := c.templates[0]; !strings.Contains(tp.LastNote, "still going") || !tp.NextRun.After(time.Now()) {
		t.Fatalf("skip: %+v", tp)
	}
	if rec := do("POST", "/api/templates/"+tpl.ID, `{"schedule":{"every":""}}`); rec.Code != 200 || c.templates[0].Schedule != nil {
		t.Fatal("clear schedule")
	}
	if rec := do("DELETE", "/api/templates/"+tpl.ID, ""); rec.Code != 200 || len(c.templates) != 0 {
		t.Fatal("delete")
	}
	if _, err := os.Stat(filepath.Join(c.dataDir, "templates.json")); err != nil {
		t.Fatal(err)
	}
}

// A scheduled task asks no questions and approves its own plan.
func TestUnattendedPlanApprovesItself(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	c := r.c
	c.settings = Settings{}
	tk := r.task
	tk.Planner, tk.Status, tk.Round, tk.Plan, tk.Unattended = "node:n1", "planning", 1, nil, true
	tk.Subtasks = nil
	tk.Messages = []TaskMessage{{ID: "m1", Round: 1, Role: "user", Kind: "text", Text: "make a dice roller"}}
	c.tasks = map[string]*Task{tk.ID: tk}
	const planJSON = `{"title":"Dice","summary":"s","language":"python","subtasks":[{"id":"s1","title":"dice","files":["dice.py"],"instructions":"write roll()","difficulty":"easy"}]}`
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if strings.Contains(spec.Messages[0].Content+spec.Messages[len(spec.Messages)-1].Content, "dice.py") {
			return &InferenceOutput{Text: "```python\ndef roll():\n    return 4\n```"}, nil
		}
		return &InferenceOutput{Text: planJSON}, nil
	}
	c.startTask(tk, c.planTask)
	deadline := time.Now().Add(testPatience)
	for time.Now().Before(deadline) {
		tk.mu.Lock()
		ok := tk.Approved != nil
		tk.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tk.mu.Lock()
	approved := tk.Approved
	var auto bool
	for _, m := range tk.Messages {
		auto = auto || strings.Contains(m.Text, "started by a schedule")
	}
	tk.mu.Unlock()
	// Stop the task and wait for it: it is still writing into the test's
	// temporary folder, and removing that folder under it fails the test.
	stopTaskAndWait(tk)
	if approved == nil || !auto {
		t.Fatalf("plan not approved on its own (approved %v)", approved)
	}
}

// stopTaskAndWait cancels a task's goroutine and waits until it has ended. The
// planner starts the build in a new goroutine when a plan approves itself, so it
// repeats until no newer one has appeared.
func stopTaskAndWait(tk *Task) {
	var last chan struct{}
	for {
		tk.mu.Lock()
		cancel, done := tk.cancel, tk.done
		tk.mu.Unlock()
		if done == nil || done == last {
			return
		}
		cancel()
		<-done
		last = done
	}
}

// Pause and Pause all stop runs without losing the schedule; resuming counts
// the next run from now. Runs are kept as history, newest first, at most 10.
// Editing the request of a scheduled task still refuses a paid planner.
func TestSchedulePauseHistoryAndEdit(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}, projects: map[string]*Project{}}
	c.settings.DefaultPlanner = "node:n1"
	m := http.NewServeMux()
	m.HandleFunc("POST /api/templates", c.handleNewTemplate)
	m.HandleFunc("POST /api/templates/{id}", c.handleEditTemplate)
	m.HandleFunc("POST /api/schedules/pause", c.handlePauseAll)
	do := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return rec
	}
	rec := do("/api/templates", `{"name":"deps","request":{"prompt":"bump deps"},"schedule":{"every":"daily","at":"02:00"}}`)
	var tpl Template
	json.Unmarshal(rec.Body.Bytes(), &tpl)
	if rec.Code != 200 || tpl.Schedule == nil {
		t.Fatalf("new %d %s", rec.Code, rec.Body)
	}
	tp := c.templates[0]
	past := func() { p := time.Now().Add(-time.Minute); c.mu.Lock(); tp.NextRun = &p; c.mu.Unlock() }

	// Paused: a due run does nothing at all.
	if rec := do("/api/templates/"+tpl.ID, `{"paused":true}`); rec.Code != 200 || tp.Paused == nil {
		t.Fatalf("pause %d %s", rec.Code, rec.Body)
	}
	past()
	c.runDue(time.Now())
	if len(tp.Runs) != 0 || tp.NextRun.After(time.Now()) {
		t.Fatalf("paused task ran: %+v", tp)
	}
	if rec := do("/api/templates/"+tpl.ID, `{"paused":false}`); rec.Code != 200 || tp.Paused != nil || !tp.NextRun.After(time.Now()) {
		t.Fatalf("resume %d %+v", rec.Code, tp)
	}

	// Pause all: same, and stored in the settings.
	if rec := do("/api/schedules/pause", `{"paused":true}`); rec.Code != 200 || !c.settings.SchedulesPaused {
		t.Fatalf("pause all %d %s", rec.Code, rec.Body)
	}
	past()
	c.runDue(time.Now())
	if len(tp.Runs) != 0 {
		t.Fatalf("ran while all paused: %+v", tp.Runs)
	}
	if rec := do("/api/schedules/pause", `{"paused":false}`); rec.Code != 200 || c.settings.SchedulesPaused || !tp.NextRun.After(time.Now()) {
		t.Fatalf("resume all %d %+v", rec.Code, tp)
	}

	// History: a due run whose previous task is still going is recorded as skipped.
	c.tasks["t0"] = &Task{ID: "t0", Status: "running", Created: time.Now()}
	c.mu.Lock()
	tp.LastTask = "t0"
	c.mu.Unlock()
	for i := 0; i < 12; i++ {
		past()
		c.runDue(time.Now())
	}
	if len(tp.Runs) != maxTplRuns || tp.Runs[0].Kind != "skipped" || !strings.Contains(tp.Runs[0].Note, "still going") {
		t.Fatalf("history %+v", tp.Runs)
	}
	c.mu.Lock()
	tp.Runs[1] = TplRun{At: time.Now(), Task: "t0", Kind: "scheduled"}
	c.mu.Unlock()
	snaps := c.templateTaskSnaps()
	c.mu.Lock()
	views := c.templateViewsLocked(snaps)
	c.mu.Unlock()
	if r := views[0].Runs[1]; r.Status != "running" {
		t.Fatalf("run view %+v", r)
	}

	// Editing the request: kept, cleaned, and a paid planner is refused while scheduled.
	if rec := do("/api/templates/"+tpl.ID, `{"request":{"prompt":"bump deps","planner":"claude"}}`); rec.Code != 400 {
		t.Fatalf("cloud planner accepted: %d %s", rec.Code, rec.Body)
	}
	if rec := do("/api/templates/"+tpl.ID, `{"request":{"prompt":"  bump all deps  ","node_label":"GPU"}}`); rec.Code != 200 || tp.Request.Prompt != "bump all deps" || tp.Request.NodeLabel != "gpu" {
		t.Fatalf("edit request %d %+v", rec.Code, tp.Request)
	}
	if rec := do("/api/templates/"+tpl.ID, `{"request":{"prompt":" "}}`); rec.Code != 400 {
		t.Fatal("empty request accepted")
	}
}
