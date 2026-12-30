package main

// Saved tasks (idea 31) and schedules (idea 32). A saved task is a stored
// new-task request (prompt and options, without images or attached files)
// that starts again with one click. It can carry a schedule (every few
// hours, daily, on chosen days, weekly or monthly), and the controller then
// starts it on its own: the planner asks no questions and the plan is
// approved without you (Task.Unattended), and the usual Finished / Failed
// notifications report the result.
//
// Safety: a scheduled task must plan on a node, never on a paid cloud planner,
// so a schedule never spends money. A run is skipped while the previous run
// of the same saved task is still going. A run missed while the controller
// was off starts when it is back if it is less than an hour late
// (catchUpWindow); older ones are skipped and noted on the saved task.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const maxTemplates = 100

// maxTplRuns is how many runs each saved task remembers for the Scheduled page.
const maxTplRuns = 10

// TplRun is one entry of a saved task's run history: a task it started, or a
// scheduled time that did not start one (skipped, missed, refused).
type TplRun struct {
	At   time.Time `json:"at"`
	Task string    `json:"task,omitempty"`
	Kind string    `json:"kind"`           // scheduled | manual | late | skipped | missed | not_started
	Note string    `json:"note,omitempty"` // why it was skipped, missed, late or not started
}

// addRunLocked puts a run at the front of t.Runs and keeps the newest few.
func (t *Template) addRunLocked(r TplRun) {
	t.Runs = append([]TplRun{r}, t.Runs...)
	if len(t.Runs) > maxTplRuns {
		t.Runs = t.Runs[:maxTplRuns]
	}
}

type Schedule struct {
	Every   string `json:"every"`             // hours | daily | days | weekly | monthly
	At      string `json:"at"`                // "02:30", controller local time; for hours, the first run of the day
	Weekday int    `json:"weekday,omitempty"` // weekly: 0 = Sunday … 6 = Saturday
	Hours   int    `json:"hours,omitempty"`   // hours: run every this many hours (1, 2, 3, 4, 6, 8 or 12)
	Days    []int  `json:"days,omitempty"`    // days: the weekdays it runs on, 0 = Sunday … 6 = Saturday
	Day     int    `json:"day,omitempty"`     // monthly: day of the month, 1 to 31 (the last day in shorter months)
}

// catchUpWindow: a run missed by less than this while the controller was off
// (a restart, an update) still starts when it is back. Older ones are skipped.
const catchUpWindow = time.Hour

type Template struct {
	ID       string     `json:"id"`
	Owner    string     `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin (users.go)
	Name     string     `json:"name"`
	Request  createReq  `json:"request"`
	Created  time.Time  `json:"created"`
	Schedule *Schedule  `json:"schedule,omitempty"`
	NextRun  *time.Time `json:"next_run,omitempty"`
	LastSlot *time.Time `json:"last_slot,omitempty"` // the scheduled time that was handled last, so a clock set back does not repeat it
	LastRun  *time.Time `json:"last_run,omitempty"`
	LastTask string     `json:"last_task,omitempty"`
	LastNote string     `json:"last_note,omitempty"` // why the last scheduled run did not start, or started late
	Paused   *time.Time `json:"paused,omitempty"`    // the schedule is kept but does not run; when it was paused
	// ModelWrote: a chat model wrote the request (project_schedule.go). Planning then opens only the addresses in it
	// that the person gave (OwnURLs). Cleared when the person writes the request themselves.
	ModelWrote bool      `json:"model_wrote,omitempty"`
	OwnURLs    []string  `json:"own_urls,omitempty"`
	Headless   bool      `json:"headless,omitempty"`  // every run, scheduled or started by hand or a token, is unattended: no questions, the plan approves itself
	Runs       []TplRun  `json:"runs,omitempty"`      // the last maxTplRuns runs, newest first
	Then       string    `json:"then,omitempty"`      // another saved task of the same person that starts when a run of this one ends (chains.go)
	ThenWhen   string    `json:"then_when,omitempty"` // "passed" (the default: done, tests not failing) or "always" (also after a failure)
	Triggers   []Trigger `json:"triggers,omitempty"`  // events that start it on its own (triggers.go)

	lateFrom time.Time // memory only: a run missed while the controller was off, caught up by runDue
}

func (s *Schedule) check() error {
	m, err := parseHM(s.At)
	if err != nil {
		return err
	}
	keep := *s
	*s = Schedule{Every: keep.Every, At: fmt.Sprintf("%02d:%02d", m/60, m%60)}
	switch keep.Every {
	case "daily":
	case "weekly":
		if keep.Weekday < 0 || keep.Weekday > 6 {
			return errors.New("weekday is 0 (Sunday) to 6 (Saturday)")
		}
		s.Weekday = keep.Weekday
	case "hours":
		if keep.Hours < 1 || keep.Hours > 12 || 24%keep.Hours != 0 {
			return errors.New("every 1, 2, 3, 4, 6, 8 or 12 hours")
		}
		s.Hours = keep.Hours
	case "days":
		var seen [7]bool
		for _, d := range keep.Days {
			if d < 0 || d > 6 {
				return errors.New("days are 0 (Sunday) to 6 (Saturday)")
			}
			seen[d] = true
		}
		for d, ok := range seen {
			if ok {
				s.Days = append(s.Days, d)
			}
		}
		if len(s.Days) == 0 {
			return errors.New("pick at least one day")
		}
	case "monthly":
		if keep.Day < 1 || keep.Day > 31 {
			return errors.New("day of the month is 1 to 31")
		}
		s.Day = keep.Day
	default:
		return errors.New("a schedule is every few hours, daily, on chosen days, weekly or monthly")
	}
	return nil
}

func (s *Schedule) onDay(d time.Weekday) bool {
	switch s.Every {
	case "weekly":
		return int(d) == s.Weekday
	case "days":
		for _, x := range s.Days {
			if x == int(d) {
				return true
			}
		}
		return false
	}
	return true
}

// next is the first scheduled time strictly after t (wall clock, so a run
// stays at 02:30 across daylight saving changes).
func (s *Schedule) next(t time.Time) time.Time {
	m, _ := parseHM(s.At)
	loc := t.Location()
	if s.Every == "monthly" {
		for i := 0; i < 14; i++ {
			first := time.Date(t.Year(), t.Month()+time.Month(i), 1, 12, 0, 0, 0, loc)
			day := min(s.Day, first.AddDate(0, 1, -1).Day())
			if d := time.Date(first.Year(), first.Month(), day, m/60, m%60, 0, 0, loc); d.After(t) {
				return d
			}
		}
	}
	step := 24 * 60
	if s.Every == "hours" && s.Hours > 0 {
		step = s.Hours * 60
	}
	for i := 0; i < 9; i++ {
		day := time.Date(t.Year(), t.Month(), t.Day()+i, 12, 0, 0, 0, loc) // noon: in some places the clocks change at midnight, which then does not exist
		if !s.onDay(day.Weekday()) {
			continue
		}
		for mm := m % step; mm < 24*60; mm += step {
			if d := time.Date(day.Year(), day.Month(), day.Day(), mm/60, mm%60, 0, 0, loc); d.After(t) {
				return d
			}
		}
	}
	return t.Add(24 * time.Hour) // not reached for a checked schedule
}

// lateNoted: a run that starts this long after its time says so.
const lateNoted = 5 * time.Minute

// nextSlot is the next run after now that has not been handled yet: a clock that was a little ahead and is set back
// must not repeat the runs it already started.
func (t *Template) nextSlot(now time.Time) time.Time {
	if t.LastSlot != nil && t.LastSlot.After(now) && t.LastSlot.Sub(now) <= 24*time.Hour {
		return t.Schedule.next(t.LastSlot.In(now.Location()))
	}
	return t.Schedule.next(now)
}

func (c *Controller) templatesPath() string { return filepath.Join(c.dataDir, "templates.json") }

func (c *Controller) loadTemplates() {
	var list []*Template
	if c.loadList("saved tasks", c.templatesPath(), "No saved task runs until then.", decodeList(&list)) != nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	allPaused := c.settings.SchedulesPaused
	c.mu.Unlock()
	for _, t := range list {
		if t.Schedule == nil || t.Schedule.check() != nil {
			t.Schedule, t.NextRun = nil, nil
			continue
		}
		if t.NextRun != nil && !t.NextRun.After(now) && t.Paused == nil && !allPaused { // a paused one missed nothing
			if now.Sub(*t.NextRun) <= catchUpWindow {
				t.lateFrom = *t.NextRun // runDue starts it at once and says it is late
				continue
			}
			t.LastNote = fmt.Sprintf("Missed the run at %s: the controller was off.", t.NextRun.Format("Mon 15:04"))
			t.addRunLocked(TplRun{At: *t.NextRun, Kind: "missed", Note: "The controller was off."})
		}
		n := t.nextSlot(now)
		if t.NextRun != nil && t.NextRun.After(n) {
			continue // planned with a later date than the clock has now: which one is wrong shows soon (runDue)
		}
		t.NextRun = &n
	}
	c.mu.Lock()
	c.templates = list
	c.mu.Unlock()
}

func (c *Controller) saveTemplatesLocked() {
	b, _ := json.MarshalIndent(c.templates, "", "  ")
	c.files.write(c.templatesPath(), b, 0o600, keepNoOld)
}

func (c *Controller) templateLocked(id string) *Template {
	for _, t := range c.templates {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// templateView adds the last run's status, and each run's task status and
// running time, for the UI.
type templateView struct {
	*Template
	LastStatus string       `json:"last_status,omitempty"`
	Runs       []tplRunView `json:"runs,omitempty"`
}

type tplRunView struct {
	TplRun
	Status  string `json:"status,omitempty"`  // the task's status, or "" when it no longer exists
	Seconds int    `json:"seconds,omitempty"` // from start to end, or to now while it works
}

// tplTaskSnap is what a saved task's view needs from one of its tasks.
type tplTaskSnap struct {
	Status  string
	Created time.Time
	Ended   *time.Time
}

// templateTaskSnaps reads the status and times of every task a saved task names. A task's lock
// must never be taken while c.mu is held (task code holds t.mu and then takes c.mu, in
// c.nodeLabel for one, so the two orders together hang the controller): the task pointers are
// collected under c.mu, and each task is read under its own lock after c.mu is released.
// c.mu must not be held.
func (c *Controller) templateTaskSnaps() map[string]tplTaskSnap {
	c.mu.Lock()
	tasks := map[string]*Task{}
	note := func(id string) {
		if id == "" {
			return
		}
		if tk := c.tasks[id]; tk != nil {
			tasks[id] = tk
		}
	}
	for _, t := range c.templates {
		note(t.LastTask)
		for _, r := range t.Runs {
			note(r.Task)
		}
	}
	c.mu.Unlock()
	snaps := make(map[string]tplTaskSnap, len(tasks))
	for id, tk := range tasks {
		tk.mu.Lock()
		sn := tplTaskSnap{Status: tk.Status, Created: tk.Created}
		if tk.Ended != nil {
			e := *tk.Ended
			sn.Ended = &e
		}
		tk.mu.Unlock()
		snaps[id] = sn
	}
	return snaps
}

// templateViewsJSON is the saved tasks with their runs' status, encoded. The views point at live
// records, so they are encoded while c.mu is held. c.mu must not be held.
func (c *Controller) templateViewsJSON(uid string) ([]byte, error) {
	snaps := c.templateTaskSnaps()
	c.mu.Lock()
	defer c.mu.Unlock()
	return json.Marshal(filterTemplates(c.templateViewsLocked(snaps), uid))
}

// templateViewsLocked builds the views from snaps (templateTaskSnaps, taken just before c.mu).
// A task that is not in snaps (deleted, or started in the moment between the two) has no status.
func (c *Controller) templateViewsLocked(snaps map[string]tplTaskSnap) []templateView {
	out := make([]templateView, 0, len(c.templates))
	now := time.Now()
	for _, t := range c.templates {
		v := templateView{Template: t}
		if sn, ok := snaps[t.LastTask]; ok && c.tasks[t.LastTask] != nil {
			v.LastStatus = sn.Status
		}
		for _, r := range t.Runs {
			rv := tplRunView{TplRun: r}
			if sn, ok := snaps[r.Task]; ok && r.Task != "" && c.tasks[r.Task] != nil {
				rv.Status = sn.Status
				end := now
				if sn.Ended != nil {
					end = *sn.Ended
				}
				rv.Seconds = int(end.Sub(sn.Created).Seconds())
			}
			v.Runs = append(v.Runs, rv)
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// scheduleAllowed refuses a schedule whose planner would cost money.
func (c *Controller) scheduleAllowed(req createReq, owner string) error {
	p := req.Planner
	explicit := p != ""
	if p == "" {
		if proj := c.getProject(req.Project); proj != nil {
			p = proj.applyDefaults(req).Planner
		}
	}
	if p == "" {
		_, _, p = c.prefsFor(owner)
	}
	if p == "" || (!explicit && p == "claude" && c.anthropicKey() == "") {
		p = "auto" // the stock default without a key: a schedule plans on a node
	}
	if isCloudPlanner(p) || p == "auto_api" {
		return errors.New("a schedule or headless task runs without you, so it must plan on a node: pick a node (or Auto) as the planner, not Claude or OpenRouter")
	}
	return nil
}

func (c *Controller) templateRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/templates", c.auth(func(w http.ResponseWriter, r *http.Request) {
		b, err := c.templateViewsJSON(c.me(r).ID)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeBytesGzip(w, r, 200, b)
	}))
	mux.HandleFunc("POST /api/templates", c.auth(c.handleNewTemplate))
	mux.HandleFunc("POST /api/templates/{id}", c.auth(c.handleEditTemplate))
	mux.HandleFunc("DELETE /api/templates/{id}", c.auth(c.handleDeleteTemplate))
	mux.HandleFunc("POST /api/templates/{id}/run", c.authRun(c.handleRunTemplate))
	mux.HandleFunc("GET /api/templates/{id}/status", c.authRun(c.handleTemplateStatus))
	mux.HandleFunc("POST /api/schedules/pause", c.auth(c.handlePauseAll))
}

func (c *Controller) handleNewTemplate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string    `json:"name"`
		Request  createReq `json:"request"`
		Schedule *Schedule `json:"schedule"`
		Headless bool      `json:"headless"`
		Then     string    `json:"then"`
		ThenWhen string    `json:"then_when"`
		Triggers []Trigger `json:"triggers"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	req.Request.Prompt = strings.TrimSpace(req.Request.Prompt)
	req.Request.Images = nil
	req.Request.NodeLabel = normLabel(req.Request.NodeLabel)
	if req.Request.Prompt == "" {
		writeJSON(w, 400, map[string]string{"error": "a saved task needs a request"})
		return
	}
	if req.Request.Project != "" && !c.canUseProject(c.me(r), req.Request.Project) {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = firstLine(req.Request.Prompt, 60)
	}
	t := &Template{ID: newID("tpl"), Owner: c.me(r).ID, Name: name, Request: req.Request, Created: time.Now(), Headless: req.Headless}
	if req.Headless {
		if err := c.scheduleAllowed(t.Request, t.Owner); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := c.setSchedule(t, req.Schedule); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if req.Then != "" {
		if err := c.setThen(t, req.Then, req.ThenWhen); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := c.setTriggers(t, req.Triggers); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	c.mu.Lock()
	mine := 0
	for _, o := range c.templates {
		if owns(t.Owner, o.Owner) {
			mine++
		}
	}
	if mine >= maxTemplates {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": fmt.Sprintf("at most %d saved tasks; delete one first", maxTemplates)})
		return
	}
	c.markWrittenLocked(t)
	c.templates = append(c.templates, t)
	c.saveTemplatesLocked()
	c.mu.Unlock()
	c.templatesSavedNow()
	writeJSON(w, 200, t)
}

// setSchedule sets or clears (nil) a template's schedule.
func (c *Controller) setSchedule(t *Template, s *Schedule) error {
	if s == nil || s.Every == "" {
		t.Schedule, t.NextRun = nil, nil
		return nil
	}
	if err := s.check(); err != nil {
		return err
	}
	if err := c.scheduleAllowed(t.Request, t.Owner); err != nil {
		return err
	}
	n := s.next(time.Now())
	t.Schedule, t.NextRun = s, &n
	return nil
}

func (c *Controller) handleEditTemplate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     *string    `json:"name"`
		Schedule *Schedule  `json:"schedule"`  // {"every": ""} clears it
		Request  *createReq `json:"request"`   // replaces the saved request
		Paused   *bool      `json:"paused"`    // pause or resume the schedule
		Headless *bool      `json:"headless"`  // runs unattended (see Template.Headless)
		Then     *string    `json:"then"`      // the saved task to run next; "" clears the chain
		ThenWhen *string    `json:"then_when"` // passed or always
		Triggers *[]Trigger `json:"triggers"`  // replaces the triggers; [] clears them
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	c.mu.Lock()
	t := c.templateLocked(r.PathValue("id"))
	if t == nil {
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("saved task")})
		return
	}
	cp := *t
	c.mu.Unlock()
	if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
		cp.Name = strings.TrimSpace(*req.Name)
	}
	if req.Request != nil {
		if cp.ModelWrote { // the addresses the person adds are theirs; what the model wrote stays its own
			cp.OwnURLs = append(slices.Clone(cp.OwnURLs), addedURLs(cp.Request.Prompt, req.Request.Prompt)...)
		}
		nr := *req.Request
		nr.Prompt = strings.TrimSpace(nr.Prompt)
		nr.Images = nil
		nr.NodeLabel = normLabel(nr.NodeLabel)
		if nr.Prompt == "" {
			writeJSON(w, 400, map[string]string{"error": "a saved task needs a request"})
			return
		}
		if nr.Project != "" && nr.Project != cp.Request.Project && !c.canUseProject(c.me(r), nr.Project) {
			writeJSON(w, 404, map[string]string{"error": gone("project")})
			return
		}
		cp.Request = nr
		if (cp.Schedule != nil && req.Schedule == nil) || (cp.Headless && req.Headless == nil) {
			if err := c.scheduleAllowed(cp.Request, cp.Owner); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
		}
	}
	if req.Schedule != nil {
		if err := c.setSchedule(&cp, req.Schedule); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.Headless != nil {
		if *req.Headless {
			if err := c.scheduleAllowed(cp.Request, cp.Owner); err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
		}
		cp.Headless = *req.Headless
	}
	if req.Then != nil || req.ThenWhen != nil {
		then, when := cp.Then, cp.ThenWhen
		if req.Then != nil {
			then = *req.Then
		}
		if req.ThenWhen != nil {
			when = *req.ThenWhen
		}
		if err := c.setThen(&cp, then, when); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.Triggers != nil {
		if err := c.setTriggers(&cp, *req.Triggers); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	} else if req.Request != nil && len(cp.Triggers) > 0 {
		if err := c.scheduleAllowed(cp.Request, cp.Owner); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.Paused != nil {
		switch {
		case *req.Paused && cp.Paused == nil:
			now := time.Now()
			cp.Paused = &now
		case !*req.Paused && cp.Paused != nil:
			cp.Paused = nil
			if cp.Schedule != nil { // resume from now: what was paused is not made up
				n := cp.Schedule.next(time.Now())
				cp.NextRun, cp.lateFrom = &n, time.Time{}
			}
		}
	}
	c.mu.Lock()
	if t := c.templateLocked(cp.ID); t != nil {
		if cp.Headless != t.Headless {
			if err := c.headlessChainLocked(&cp); err != nil {
				c.mu.Unlock()
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
		}
		// Runs started while this edit was checked (a schedule, a chain or an event trigger) stay recorded.
		cp.Runs, cp.LastRun, cp.LastTask, cp.LastNote = t.Runs, t.LastRun, t.LastTask, t.LastNote
		if req.Schedule == nil && req.Paused == nil { // and a run that came due meanwhile is not started again
			cp.Schedule, cp.Paused, cp.NextRun, cp.LastSlot, cp.lateFrom = t.Schedule, t.Paused, t.NextRun, t.LastSlot, t.lateFrom
		}
		*t = cp
		c.saveTemplatesLocked()
	}
	c.mu.Unlock()
	c.templatesSavedNow()
	writeJSON(w, 200, cp)
}

func (c *Controller) handleDeleteTemplate(w http.ResponseWriter, r *http.Request) {
	defer c.templatesSavedNow() // before the answer leaves, once c.mu is free (asyncwrite.go)
	id := r.PathValue("id")
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, t := range c.templates {
		if t.ID == id {
			c.templates = append(c.templates[:i], c.templates[i+1:]...)
			c.saveTemplatesLocked()
			writeJSON(w, 200, map[string]bool{"ok": true})
			return
		}
	}
	writeJSON(w, 404, map[string]string{"error": gone("saved task")})
}

// handleRunTemplate starts a saved task now, as if typed in (questions and
// plan approval as usual).
func (c *Controller) handleRunTemplate(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	t := c.templateLocked(r.PathValue("id"))
	var req createReq
	var last string
	headless := false
	if t != nil {
		req, last, headless = t.Request, t.LastTask, t.Headless
	}
	c.mu.Unlock()
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("saved task")})
		return
	}
	kind := "manual"
	if viaRunToken(r) {
		kind = "trigger"
	}
	if viaRunToken(r) && !headless {
		// A run-only token never starts a task that then waits for a person: it is for unattended work.
		writeJSON(w, 409, map[string]string{"error": "this saved task is not headless; turn on Headless for it first, or use a full-access token"})
		return
	}
	if headless {
		if prev := c.getTask(last); prev != nil && taskActive(prev) {
			writeJSON(w, 409, map[string]string{"error": "the previous run is still going", "task": prev.ID})
			return
		}
	}
	tk, code, err := c.createTask(req, nil, createOpts{Template: t.ID, Unattended: headless})
	if err != nil {
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	c.mu.Lock()
	now := time.Now()
	if t := c.templateLocked(t.ID); t != nil { // it may have been deleted meanwhile
		t.LastRun, t.LastTask, t.LastNote = &now, tk.ID, ""
		t.addRunLocked(TplRun{At: now, Task: tk.ID, Kind: kind})
		c.saveTemplatesLocked()
	}
	c.mu.Unlock()
	c.templatesSavedNow()
	writeJSON(w, 200, map[string]string{"id": tk.ID})
}

// handleTemplateStatus tells a script how the saved task's last run is going,
// without the plan, files or conversation: id, status, test status, result size.
func (c *Controller) handleTemplateStatus(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	t := c.templateLocked(r.PathValue("id"))
	last := ""
	if t != nil {
		last = t.LastTask
	}
	c.mu.Unlock()
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("saved task")})
		return
	}
	tk := c.getTask(last)
	if tk == nil {
		writeJSON(w, 200, map[string]any{"task": "", "status": "never_run"})
		return
	}
	tk.mu.Lock()
	out := map[string]any{"task": tk.ID, "status": tk.Status, "test_status": tk.TestStatus, "build_status": tk.BuildStatus, "auto_resume": tk.AutoResume, "cap_kind": tk.CapKind,
		"created": tk.Created, "ended": tk.Ended, "result_bytes": tk.ResultBytes}
	tk.mu.Unlock()
	writeJSON(w, 200, out)
}

// runDue starts every scheduled template whose time has come.
func (c *Controller) runDue(now time.Time) {
	type due struct {
		id    string
		req   createReq
		last  string
		late  time.Time
		owner string
	}
	var list []due
	changed := false
	if c.clk.impossible(now) {
		return // the clock was not set yet after a start: every plan stays until it is
	}
	steady := c.clk.steady(now)
	c.mu.Lock()
	if c.settings.SchedulesPaused {
		c.mu.Unlock()
		return
	}
	for _, t := range c.templates {
		if t.Schedule == nil || t.NextRun == nil || t.Paused != nil {
			continue
		}
		if t.NextRun.After(now) {
			// Later than the schedule asks for: planned while the clock was ahead. Once nobody has set the clock for a
			// while, today's date is taken as the right one.
			if n := t.nextSlot(now); steady && t.NextRun.After(n) {
				t.NextRun, changed = &n, true
			}
			continue
		}
		slot := *t.NextRun
		n := t.Schedule.next(now)
		t.NextRun, changed = &n, true
		if now.Sub(slot) > catchUpWindow { // as after a restart: too late to make up for
			t.LastNote = fmt.Sprintf("Missed the run at %s: the controller was asleep, or its clock was set forward.", slot.Format("Mon 15:04"))
			t.addRunLocked(TplRun{At: slot, Kind: "missed", Note: "The controller was asleep, or its clock was set forward."})
			t.lateFrom = time.Time{}
			continue
		}
		t.LastSlot = &slot // a missed one is not noted: it may still come, if the clock was wrong
		if t.lateFrom.IsZero() && now.Sub(slot) > lateNoted {
			t.lateFrom = slot
		}
		if c.activeUserLocked(ownerID(t.Owner)) == nil {
			// Disabling an account stops its schedules too; they pick up
			// again at the next time once the account is enabled.
			t.addRunLocked(TplRun{At: now, Kind: "not_started", Note: "Did not start: the account that owns this saved task is disabled."})
			t.lateFrom = time.Time{}
			continue
		}
		if c.projectPausedLocked(t.Request.Project) {
			t.addRunLocked(TplRun{At: now, Kind: "skipped", Note: "The project was paused."})
			t.LastNote = "Skipped: the project was paused."
			t.lateFrom = time.Time{}
			continue
		}
		list = append(list, due{t.ID, t.Request, t.LastTask, t.lateFrom, t.Owner})
		t.lateFrom = time.Time{}
	}
	if changed {
		c.saveTemplatesLocked()
	}
	c.mu.Unlock()
	if len(list) > 0 {
		c.templatesSavedNow() // that these runs are taken: a crash would start them again
	}
	for _, d := range list {
		note := ""
		var taskID string
		if prev := c.getTask(d.last); prev != nil && taskActive(prev) {
			note = "Skipped: the previous run was still going."
		} else if tk, _, err := c.createTask(d.req, nil, createOpts{Unattended: true, Template: d.id}); err != nil {
			note = "Did not start: " + err.Error()
		} else {
			taskID = tk.ID
		}
		if taskID != "" && !d.late.IsZero() {
			note = fmt.Sprintf("Started late: the controller was off or asleep at %s.", d.late.Format("15:04"))
		}
		run := TplRun{At: now, Task: taskID, Kind: "scheduled"}
		switch {
		case taskID != "" && !d.late.IsZero():
			run.Kind, run.Note = "late", note
		case strings.HasPrefix(note, "Skipped"):
			run.Kind, run.Note = "skipped", "The previous run was still going."
		case note != "":
			run.Kind, run.Note = "not_started", strings.TrimPrefix(note, "Did not start: ")
		}
		c.mu.Lock()
		if t := c.templateLocked(d.id); t != nil {
			t.LastNote = note
			if taskID != "" {
				t.LastRun, t.LastTask = &now, taskID
			}
			t.addRunLocked(run)
			c.saveTemplatesLocked()
		}
		c.mu.Unlock()
		if note != "" && taskID == "" {
			log.Printf("saved task %s: %s", d.id, note)
			go c.deliverNotificationTo(d.owner, "failed", "Scheduled task", note, "")
		}
	}
}

// taskActive: the task has not reached a resting state.
func taskActive(t *Task) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch t.Status {
	case "done", "failed", "cancelled", "interrupted", "awaiting_answers", "awaiting_approval", "paused_cap":
		return false
	}
	return true
}

func (c *Controller) templateLoop() {
	go c.triggerLoop()
	for {
		now := time.Now()
		time.Sleep(time.Until(now.Truncate(time.Minute).Add(time.Minute + time.Second)))
		if !c.safeMode {
			c.runDue(time.Now())
			c.stopOverlongUnattended(time.Now())
		}
	}
}

// handlePauseAll stops (or starts again) every schedule at once without
// changing them. Run now still works. On resume each next run is counted from
// now, so what was paused is not made up.
func (c *Controller) handlePauseAll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused bool `json:"paused"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	was := false
	err := c.saveSettings(func(s *Settings) error {
		was, s.SchedulesPaused = s.SchedulesPaused, req.Paused
		return nil
	}, func() {
		if !was || req.Paused {
			return
		}
		now := time.Now()
		for _, t := range c.templates {
			if t.Schedule != nil {
				n := t.Schedule.next(now)
				t.NextRun, t.lateFrom = &n, time.Time{}
			}
		}
		c.saveTemplatesLocked()
	})
	c.templatesSavedNow()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"paused": req.Paused})
}

// utcOffsetMinutes is the controller's offset from UTC now, so the web UI can
// show schedule times by the controller's clock whatever the browser's zone.
func utcOffsetMinutes() int {
	_, off := time.Now().Zone()
	return off / 60
}
