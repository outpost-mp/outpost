package main

// Event triggers: a saved task can start on its own when something happens inside Outpost,
// from a small fixed list of events (there is no hook or plugin format):
//
//	task_done, task_failed   a task of the owner ends (optionally only in one project)
//	artifact_added           the owner uploads a file to a project's Artifacts (optionally matching a name pattern)
//	node_online, node_offline a node comes back, or has been gone for 5 minutes (admins only)
//	model_failed             loading or copying a model on a node failed (admins only)
//
// A triggered run is unattended, exactly like a scheduled one (unattended.go): it plans on a
// node, runs commands only on sandboxed nodes and stops after 4 hours. It runs as the saved
// task's owner. Guards:
//   - storms: events for the same saved task within triggerDebounce start one run; a saved task
//     starts at most triggerMaxPerHour runs an hour from events, and never while its last run works;
//   - loops: a triggered run carries the chain history (Task.Chain, chains.go), and an event caused
//     by a task whose history already holds the saved task, or is maxChainSteps long, starts nothing;
//   - Pause all and pausing the saved task stop its triggers too; a disabled owner's triggers do nothing.
//
// Events are queued on a buffered channel, so fireEvent may be called with any lock held. The hub's
// own lock is never held together with c.mu.

import (
	"errors"
	"fmt"
	"log"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxTriggers       = 5                // triggers on one saved task
	triggerDebounce   = 30 * time.Second // events this close together start one run
	triggerMaxPerHour = 6                // runs started by events, per saved task, in any hour
	triggerQueue      = 256              // events waiting to be matched; more are dropped (and logged)
)

// Trigger is one "start when" line of a saved task.
type Trigger struct {
	Event   string `json:"event"`             // one of triggerEvents
	Project string `json:"project,omitempty"` // task_*: only tasks in this project ("" any of the owner's); artifact_added: required
	Node    string `json:"node,omitempty"`    // node_*, model_failed: only this node ("" any)
	Match   string `json:"match,omitempty"`   // artifact_added: a name pattern such as *.csv ("" any file)
}

// triggerEvents lists the events and whether only an admin's saved task may use them.
var triggerEvents = map[string]bool{
	"task_done": false, "task_failed": false, "artifact_added": false,
	"node_online": true, "node_offline": true, "model_failed": true,
}

// ctlEvent is something that happened, as the trigger hub sees it.
type ctlEvent struct {
	Kind    string
	Owner   string   // task_*: the task's owner; artifact_added: who uploaded
	Project string   // task_*, artifact_added
	Node    string   // node_*, model_failed: node id
	Paths   []string // artifact_added: the files uploaded
	Origin  []string // task_*: the saved tasks in the finished task's chain history (loop guard)
	Text    string   // what happened, for the run note
}

type triggerHub struct {
	once    sync.Once
	ch      chan ctlEvent
	mu      sync.Mutex
	pending map[string]*trigPending // saved task id -> run waiting for the debounce to end
	starts  map[string][]time.Time  // saved task id -> runs started by events in the last hour
	dropped atomic.Int64            // events dropped on a full queue (logged now and then, not each)
}

type trigPending struct {
	due    time.Time
	text   string   // the first event
	count  int      // events combined into this run
	origin []string // the longest chain history among them
}

func (h *triggerHub) init() {
	h.once.Do(func() {
		h.ch = make(chan ctlEvent, triggerQueue)
		h.pending = map[string]*trigPending{}
		h.starts = map[string][]time.Time{}
	})
}

// fireEvent queues ev for the trigger loop. It never blocks, so it may be called with locks held.
func (c *Controller) fireEvent(ev ctlEvent) {
	c.trig.init()
	select {
	case c.trig.ch <- ev:
	default:
		if n := c.trig.dropped.Add(1); n%100 == 1 {
			log.Printf("triggers: event queue full, dropped %s (%d dropped so far)", ev.Kind, n)
		}
	}
}

// triggerLoop matches queued events and starts runs whose debounce has ended.
func (c *Controller) triggerLoop() {
	c.trig.init()
	next := time.After(2 * time.Second)
	for {
		var tick <-chan time.Time // only while a run waits: this loop is the only one that adds and removes them
		c.trig.mu.Lock()
		if len(c.trig.pending) > 0 {
			tick = next
		}
		c.trig.mu.Unlock()
		select {
		case ev := <-c.trig.ch:
			c.matchEvent(ev, time.Now())
		case now := <-tick:
			next = time.After(2 * time.Second)
			if !c.safeMode {
				c.startDueTriggers(now)
			}
		}
	}
}

// fireTaskEvent is called when a task ends done or failed.
func (c *Controller) fireTaskEvent(t *Task) {
	t.mu.Lock()
	status, owner, proj, tpl, title := t.Status, t.Owner, t.ProjectID, t.Template, t.Title
	origin := append([]string(nil), t.Chain...)
	t.mu.Unlock()
	if len(origin) == 0 && tpl != "" {
		origin = []string{tpl}
	}
	if strings.TrimSpace(title) == "" {
		title = "a task"
	}
	switch status {
	case "done":
		c.fireEvent(ctlEvent{Kind: "task_done", Owner: owner, Project: proj, Origin: origin, Text: fmt.Sprintf("%q finished", title)})
	case "failed":
		c.fireEvent(ctlEvent{Kind: "task_failed", Owner: owner, Project: proj, Origin: origin, Text: fmt.Sprintf("%q failed", title)})
	}
}

// eventMatches reports whether tr fires for ev, before the owner's access is checked.
func (tr Trigger) eventMatches(ev ctlEvent) bool {
	if tr.Event != ev.Kind {
		return false
	}
	switch ev.Kind {
	case "task_done", "task_failed":
		return tr.Project == "" || tr.Project == ev.Project
	case "artifact_added":
		if tr.Project != ev.Project {
			return false
		}
		if tr.Match == "" {
			return true
		}
		match := strings.ToLower(tr.Match) // "*.csv" is meant for REPORT.CSV too
		for _, p := range ev.Paths {
			p = strings.ToLower(p)
			if ok, _ := path.Match(match, path.Base(p)); ok {
				return true
			}
			if ok, _ := path.Match(match, p); ok {
				return true
			}
		}
		return false
	case "node_online", "node_offline", "model_failed":
		return tr.Node == "" || tr.Node == ev.Node
	}
	return false
}

// matchEvent finds the saved tasks that ev starts and puts them in pending (or adds to a pending run).
func (c *Controller) matchEvent(ev ctlEvent, now time.Time) {
	type cand struct {
		id, owner string
		admin     bool
	}
	var list []cand
	c.mu.Lock()
	for _, t := range c.templates {
		if t.Paused != nil {
			continue
		}
		for _, tr := range t.Triggers {
			if tr.eventMatches(ev) {
				list = append(list, cand{t.ID, ownerID(t.Owner), c.activeUserLocked(ownerID(t.Owner)).isAdmin()})
				break
			}
		}
	}
	c.mu.Unlock()
	for _, cd := range list {
		switch ev.Kind {
		case "task_done", "task_failed":
			if ownerID(ev.Owner) != cd.owner {
				continue // only your own tasks start your saved tasks
			}
		case "artifact_added":
			// Only the owner's own uploads (in the web UI or with their token): a shared project's other
			// members must not start an unattended run that works as the owner on a file they chose.
			if ownerID(ev.Owner) != cd.owner || c.projectAccess(cd.owner, c.getProject(ev.Project)) == "" {
				continue
			}
		default:
			if !cd.admin { // cluster events are for admins (a plain user could have set it before losing the role)
				continue
			}
		}
		if loopsBack(ev.Origin, cd.id) {
			log.Printf("triggers: %s not started by %s: it is already in the chain that caused the event", cd.id, ev.Kind)
			continue
		}
		c.trig.mu.Lock()
		p := c.trig.pending[cd.id]
		if p == nil {
			p = &trigPending{due: now.Add(triggerDebounce), text: ev.Text}
			c.trig.pending[cd.id] = p
		}
		p.count++
		if len(ev.Origin) > len(p.origin) {
			p.origin = append([]string(nil), ev.Origin...)
		}
		c.trig.mu.Unlock()
	}
}

// loopsBack: a run of id caused by a task with this chain history would repeat a step or make it too long.
func loopsBack(origin []string, id string) bool {
	if len(origin) >= maxChainSteps {
		return true
	}
	for _, o := range origin {
		if o == id {
			return true
		}
	}
	return false
}

// startDueTriggers starts every pending run whose debounce has ended.
func (c *Controller) startDueTriggers(now time.Time) {
	type due struct {
		id string
		p  *trigPending
	}
	var list []due
	c.trig.mu.Lock()
	for id, p := range c.trig.pending {
		if !p.due.After(now) {
			list = append(list, due{id, p})
			delete(c.trig.pending, id)
		}
	}
	c.trig.mu.Unlock()
	for _, d := range list {
		c.startTriggered(d.id, d.p, now)
	}
}

// startTriggered starts one triggered run of saved task id, or notes why not.
func (c *Controller) startTriggered(id string, p *trigPending, now time.Time) {
	what := p.text
	if p.count > 1 {
		what = fmt.Sprintf("%s (and %d more event%s)", p.text, p.count-1, map[bool]string{true: "", false: "s"}[p.count == 2])
	}
	note := func(kind, why string) {
		c.mu.Lock()
		if t := c.templateLocked(id); t != nil {
			t.addRunLocked(TplRun{At: now, Kind: kind, Note: why})
			c.saveTemplatesLocked()
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	t := c.templateLocked(id)
	if t == nil || t.Paused != nil || len(t.Triggers) == 0 {
		c.mu.Unlock()
		return // deleted, paused or its triggers removed since the event
	}
	req, last, owner := t.Request, t.LastTask, t.Owner
	paused := c.settings.SchedulesPaused
	active := c.activeUserLocked(ownerID(owner)) != nil
	held := c.projectPausedLocked(req.Project)
	c.mu.Unlock()
	switch {
	case held:
		note("skipped", "Not started after "+what+": the project is paused.")
		return
	case paused:
		note("skipped", "Not started after "+what+": everything that starts on its own is paused.")
		return
	case !active:
		note("not_started", "Did not start after "+what+": the account that owns this saved task is disabled.")
		return
	}
	if prev := c.getTask(last); prev != nil && taskActive(prev) {
		note("skipped", "Not started after "+what+": the previous run was still going.")
		return
	}
	c.trig.mu.Lock()
	recent := c.trig.starts[id][:0]
	for _, at := range c.trig.starts[id] {
		if now.Sub(at) < time.Hour {
			recent = append(recent, at)
		}
	}
	c.trig.starts[id] = recent
	over := len(recent) >= triggerMaxPerHour
	if !over {
		c.trig.starts[id] = append(recent, now)
	}
	c.trig.mu.Unlock()
	if over {
		note("skipped", fmt.Sprintf("Not started after %s: events start at most %d runs an hour.", what, triggerMaxPerHour))
		return
	}
	chain := append(append([]string(nil), p.origin...), id)
	tk, _, err := c.createTask(req, nil, createOpts{Unattended: true, Template: id, Chain: chain})
	c.mu.Lock()
	if t := c.templateLocked(id); t != nil {
		if err != nil {
			t.addRunLocked(TplRun{At: now, Kind: "not_started", Note: "Did not start after " + what + ": " + err.Error()})
		} else {
			t.LastRun, t.LastTask, t.LastNote = &now, tk.ID, ""
			t.addRunLocked(TplRun{At: now, Task: tk.ID, Kind: "event", Note: "After " + what + "."})
		}
		c.saveTemplatesLocked()
	}
	c.mu.Unlock()
	if err != nil {
		c.trig.mu.Lock() // a start that failed does not use up one of the hour's runs
		if l := c.trig.starts[id]; len(l) > 0 && l[len(l)-1].Equal(now) {
			c.trig.starts[id] = l[:len(l)-1]
		}
		c.trig.mu.Unlock()
		log.Printf("triggers: saved task %s did not start: %v", id, explainErr(err))
		go c.deliverNotificationTo(owner, "failed", "Triggered task", "Did not start after "+what+": "+err.Error(), "")
	}
}

// setTriggers validates and stores the triggers of cp (a copy being edited). An empty list clears them.
func (c *Controller) setTriggers(cp *Template, list []Trigger) error {
	if len(list) == 0 {
		cp.Triggers = nil
		return nil
	}
	if len(list) > maxTriggers {
		return fmt.Errorf("a saved task has at most %d triggers", maxTriggers)
	}
	if err := c.scheduleAllowed(cp.Request, cp.Owner); err != nil {
		return err
	}
	c.mu.Lock()
	admin := c.activeUserLocked(ownerID(cp.Owner)).isAdmin()
	c.mu.Unlock()
	out := make([]Trigger, 0, len(list))
	seen, kept := map[Trigger]bool{}, map[Trigger]bool{}
	for _, tr := range cp.Triggers {
		kept[tr] = true
	}
	for _, tr := range list {
		adminOnly, ok := triggerEvents[tr.Event]
		if !ok {
			return fmt.Errorf("unknown trigger event %q: pick one from the list", tr.Event)
		}
		if adminOnly && !admin {
			return errors.New("node and model events are for admins")
		}
		tr.Project, tr.Node, tr.Match = strings.TrimSpace(tr.Project), strings.TrimSpace(tr.Node), strings.TrimSpace(tr.Match)
		if kept[tr] {
			// Saved before and sent back unchanged: keep it even if its node or project has gone since (it
			// then matches nothing), so editing the name does not fail or widen it to "any".
			if !seen[tr] {
				seen[tr] = true
				out = append(out, tr)
			}
			continue
		}
		switch tr.Event {
		case "task_done", "task_failed":
			tr.Node, tr.Match = "", ""
		case "artifact_added":
			tr.Node = ""
			if tr.Project == "" {
				return errors.New("pick the project whose Artifacts to watch")
			}
			if len(tr.Match) > 100 || strings.ContainsAny(tr.Match, "\x00\n") {
				return errors.New("the name pattern is too long")
			}
			if _, err := path.Match(tr.Match, ""); err != nil {
				return fmt.Errorf("%q is not a usable name pattern (use * and ?, for example *.csv)", tr.Match)
			}
		default:
			tr.Project, tr.Match = "", ""
			if tr.Node != "" {
				c.mu.Lock()
				_, known := c.nodes[tr.Node]
				c.mu.Unlock()
				if !known {
					return errors.New(gone("node"))
				}
			}
		}
		if tr.Project != "" {
			p := c.getProject(normProjectID(tr.Project))
			if p == nil || c.projectAccess(ownerID(cp.Owner), p) == "" {
				return errors.New(gone("project"))
			}
			tr.Project = p.ID
		}
		if !seen[tr] {
			seen[tr] = true
			out = append(out, tr)
		}
	}
	cp.Triggers = out
	return nil
}

// firstUploadName names an upload for a run note: the first file, and how many more.
func firstUploadName(saved []string) string {
	if len(saved) == 0 {
		return "a file"
	}
	if len(saved) == 1 {
		return saved[0]
	}
	return fmt.Sprintf("%s and %d more", saved[0], len(saved)-1)
}
