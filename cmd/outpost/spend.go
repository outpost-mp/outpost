package main

// Cloud spending: a small ledger of what Claude and OpenRouter cost, per day and per
// task, kept in spend.json on the controller so deleting a task does not erase what it
// cost. The Spending page (web/spending.js) reads it, and the optional monthly cap
// (Settings.MonthlyCapUSD) pauses cloud planner calls once the month's spend would pass
// it; tasks on local planners are not affected.
//
// The ledger starts the first time a controller with this code runs: it is seeded from
// the tasks on disk, each task's whole cost counted on the day it was created (earlier
// per-call times were never recorded). From then on every cloud call is added as it
// happens. Times are in the controller's local time zone.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"outpost/internal/store"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"outpost/internal/llm"
)

// spendKeepMonths is how many months the ledger keeps.
const spendKeepMonths = 24

type spendDay struct {
	Claude     float64 `json:"claude,omitempty"`
	OpenRouter float64 `json:"openrouter,omitempty"`
	Calls      int     `json:"calls,omitempty"`
}

type spendTask struct {
	Title   string  `json:"title"`
	Planner string  `json:"planner"` // label, e.g. "Claude Sonnet 5.5"
	Calls   int     `json:"calls"`
	In      int     `json:"in"`
	Out     int     `json:"out"`
	USD     float64 `json:"usd"`
	Deleted bool    `json:"deleted,omitempty"`
	Owner   string  `json:"owner,omitempty"` // account id of whoever the cost belongs to (the admin's id for an admin); empty on older entries
	// What of USD each provider took: a task can use both. Both are zero on older entries (spendSplit).
	ClaudeUSD float64 `json:"claude_usd,omitempty"`
	ORUSD     float64 `json:"openrouter_usd,omitempty"`
}

type spendMonth struct {
	Days     map[string]*spendDay  `json:"days"`               // "01".."31"
	Tasks    map[string]*spendTask `json:"tasks"`              // by task id
	Projects map[string]float64    `json:"projects,omitempty"` // what each project cost (project_cap.go)
}

type spendLedger struct {
	mu     sync.Mutex
	path   string
	clk    *clockWatch            // nil (tests) trusts the clock
	Months map[string]*spendMonth `json:"months"` // "2026-11"
}

// addProject counts a cost under the project it belongs to, "" for none.
func (m *spendMonth) addProject(id string, usd float64) {
	if id == "" {
		return
	}
	if m.Projects == nil {
		m.Projects = map[string]float64{}
	}
	m.Projects[id] += usd
}

func monthKey(t time.Time) string { return t.Format("2006-01") }

func (l *spendLedger) monthLocked(key string) *spendMonth {
	if l.Months == nil {
		l.Months = map[string]*spendMonth{}
	}
	m := l.Months[key]
	if m == nil {
		m = &spendMonth{Days: map[string]*spendDay{}, Tasks: map[string]*spendTask{}}
		l.Months[key] = m
	}
	if m.Days == nil {
		m.Days = map[string]*spendDay{}
	}
	if m.Tasks == nil {
		m.Tasks = map[string]*spendTask{}
	}
	return m
}

// addLocked records one call (or, when seeding, a whole task) at time at. An owner, when given,
// is kept on the entry so a person's view still counts it after the task is deleted.
func (l *spendLedger) addLocked(at time.Time, provider, taskID, title, planner string, calls, in, out int, usd float64, owner ...string) {
	m := l.monthLocked(monthKey(at))
	dk := at.Format("02")
	d := m.Days[dk]
	if d == nil {
		d = &spendDay{}
		m.Days[dk] = d
	}
	if provider == "openrouter" {
		d.OpenRouter += usd
	} else {
		d.Claude += usd
	}
	d.Calls += calls
	if taskID == "" {
		return
	}
	ts := m.Tasks[taskID]
	if ts == nil {
		ts = &spendTask{}
		m.Tasks[taskID] = ts
	}
	if ts.Planner = planner; !ts.Deleted { // a call that ends after its task was deleted does not bring the title back
		ts.Title = title
	}
	if len(owner) > 0 && owner[0] != "" {
		ts.Owner = owner[0]
	}
	ts.Calls += calls
	ts.In += in
	ts.Out += out
	ts.USD += usd
	if provider == "openrouter" {
		ts.ORUSD += usd
	} else {
		ts.ClaudeUSD += usd
	}
}

// spendSplit is the entry's cost by provider. What an older version recorded has no split, and counts for the planner
// named last.
func (ts *spendTask) spendSplit() (claude, openrouter float64) {
	claude, openrouter = ts.ClaudeUSD, ts.ORUSD
	if rest := ts.USD - claude - openrouter; rest > 1e-9 {
		if strings.HasPrefix(ts.Planner, "Claude") {
			claude += rest
		} else {
			openrouter += rest
		}
	}
	return claude, openrouter
}

func (l *spendLedger) pruneLocked(now time.Time) {
	if l.clk != nil && !l.clk.settled(now) {
		return
	}
	oldest := monthKey(time.Date(now.Year(), now.Month()-spendKeepMonths+1, 1, 0, 0, 0, 0, now.Location()))
	for k := range l.Months {
		if k < oldest {
			delete(l.Months, k)
		}
	}
}

func (l *spendLedger) saveLocked() error { return l.saveHowLocked(keepBackup) }

func (l *spendLedger) saveHowLocked(how store.Kept) error {
	if l.path == "" {
		return nil
	}
	b, _ := json.Marshal(l)
	return keepFile("the spending record", l.path, b, 0o600, how)
}

// monthTotal is what the cloud planners cost in the month of now.
func (l *spendLedger) monthTotal(now time.Time) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	m := l.Months[monthKey(now)]
	if m == nil {
		return 0
	}
	sum := 0.0
	for _, d := range m.Days {
		sum += d.Claude + d.OpenRouter
	}
	return sum
}

// spendLedger returns the controller's ledger, loading (or seeding) it on first use.
func (c *Controller) spendLedger() *spendLedger {
	c.spendOnce.Do(func() {
		l := &spendLedger{clk: &c.clk}
		if c.dataDir != "" {
			l.path = filepath.Join(c.dataDir, "spend.json")
		}
		if l.path != "" {
			if c.loadList("cloud spending", l.path, "The Usage page starts again from the tasks on disk.", func(b []byte) error {
				l.Months = nil
				return json.Unmarshal(b, l)
			}) != nil {
				l.Months = nil
				c.seedSpend(l)
			}
		}
		c.spend = l
	})
	return c.spend
}

// seedSpend fills a new ledger from the tasks on disk.
func (c *Controller) seedSpend(l *spendLedger) {
	c.mu.Lock()
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		id, title, planner, model, orModel, created := t.ID, t.Title, t.Planner, t.ClaudeModel, t.ORModel, t.Created
		owner := ownerID(t.Owner)
		calls, in, out, usd := t.ClaudeCalls, t.ClaudeIn+t.ClaudeCacheR+t.ClaudeCacheW, t.ClaudeOut, t.CostUSD
		project := t.ProjectID
		if title == "" {
			title = firstLine(t.Prompt, 80)
		}
		t.mu.Unlock()
		if usd <= 0 {
			continue
		}
		provider := "claude" // a task that switched planners is counted under the one it has now
		if planner == "openrouter" {
			provider = "openrouter"
		}
		l.addLocked(created, provider, id, title, c.spendPlannerLabel(provider, model, orModel), calls, in, out, usd, owner)
		l.monthLocked(monthKey(created)).addProject(project, usd)
	}
	l.pruneLocked(time.Now())
	_ = l.saveLocked()
}

func (c *Controller) spendPlannerLabel(provider, model, orModel string) string {
	if provider == "openrouter" {
		return "OpenRouter · " + openRouterLabel(orModel)
	}
	if model != "" {
		return llm.ClaudeLabel(model)
	}
	return "Claude"
}

// recordSpend adds one cloud call to the ledger.
func (c *Controller) recordSpend(t *Task, provider string, resp *llmResponse) {
	if resp == nil {
		return
	}
	t.mu.Lock()
	id, title, model, orModel, owner := t.ID, t.Title, t.ClaudeModel, t.ORModel, ownerID(t.Owner)
	project := t.ProjectID // from the task itself: it may have been deleted while the call ran
	if title == "" {
		title = firstLine(t.Prompt, 80)
	}
	t.mu.Unlock()
	if err := c.recordSpendIn(project, provider, id, title, c.spendPlannerLabel(provider, model, orModel), resp, owner); err != nil {
		t.logf("warn", "Could not save the spending ledger: %v", err)
	}
}

// recordSpendFor adds one cloud call under any id: a task, or a project
// conversation ("projchat_<project id>"). A caller whose chat can be deleted while the call runs uses recordSpendIn.
func (c *Controller) recordSpendFor(provider, id, title, label string, resp *llmResponse, owner ...string) error {
	return c.recordSpendIn(c.spendProject(id), provider, id, title, label, resp, owner...)
}

// recordSpendIn is recordSpendFor for a call whose project ("" for none) was looked up before it.
func (c *Controller) recordSpendIn(project, provider, id, title, label string, resp *llmResponse, owner ...string) error {
	if resp == nil {
		return nil
	}
	// A call that ends after its task was deleted (OpenRouter's cost can take a while) keeps its cost, not its title.
	l := c.spendLedger()
	now := time.Now()
	l.mu.Lock()
	// Looked at under l.mu, so that a deletion either is seen here or finds this entry (l.mu is never taken under c.mu).
	item, _, _ := strings.Cut(id, "@") // spendIDFor
	for _, prefix := range []string{"projchat_", "projdraft_", "prreview_"} {
		item = strings.TrimPrefix(item, prefix)
	}
	c.mu.Lock()
	_, gone := c.forgotten[item]
	c.mu.Unlock()
	if gone {
		title = ""
	}
	l.addLocked(now, provider, id, title, label, 1, resp.InTokens+resp.CacheRead+resp.CacheWrite, resp.OutTokens, resp.CostUSD, owner...)
	if gone {
		if ts := l.Months[monthKey(now)].Tasks[id]; ts != nil {
			ts.Deleted, ts.Title = true, ""
		}
	}
	l.monthLocked(monthKey(now)).addProject(project, resp.CostUSD)
	l.pruneLocked(now)
	err := l.saveLocked()
	l.mu.Unlock()
	return err
}

// spendIDFor is the ledger's id for what a person spent in a project outside its tasks. The owner's is the project's;
// anyone else has an entry of their own, so that each sees what is theirs on the Usage page.
func spendIDFor(prefix string, p *Project, uid string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if owns(uid, p.Owner) {
		return prefix + p.ID
	}
	return prefix + p.ID + "@" + ownerID(uid)
}

// spendRename and spendDeleted keep the ledger's task titles in step with the sidebar. A deleted task keeps its cost
// and loses its title: the title is the person's own words, and deleting the task deletes those everywhere.
func (c *Controller) spendRename(id, title string) {
	if title == "" {
		return
	}
	c.spendMark(func(ts *spendTask) { ts.Title = title }, keepBackup, id)
}

func (c *Controller) spendDeleted(ids ...string) {
	// The previous copy holds the title, so it is replaced as well.
	c.spendMark(func(ts *spendTask) { ts.Deleted, ts.Title = true, "" }, keepNoOld, ids...)
}

// spendChatDeleted marks what a deleted chat's web searches and second opinions cost, so that the Usage page offers no
// link to them. Their titles say only what kind of call it was, so they stay.
func (c *Controller) spendChatDeleted(id string) {
	c.spendMark(func(ts *spendTask) { ts.Deleted = true }, keepBackup, "chat_"+id, "opinion_"+id)
}

func (c *Controller) spendMark(change func(*spendTask), how store.Kept, ids ...string) {
	l := c.spendLedger()
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := false
	for _, m := range l.Months {
		for key, ts := range m.Tasks {
			if base, _, _ := strings.Cut(key, "@"); ts != nil && slices.Contains(ids, base) { // with each person's own (spendIDFor)
				change(ts)
				changed = true
			}
		}
	}
	if changed {
		_ = l.saveHowLocked(how)
	}
}

// monthlyCap returns the monthly cap (0 = off) and what this month has cost so far.
func (c *Controller) monthlyCap() (limit, spent float64) {
	c.mu.Lock()
	limit = c.settings.MonthlyCapUSD
	c.mu.Unlock()
	if limit <= 0 {
		return 0, 0
	}
	return limit, c.spendLedger().monthTotal(time.Now())
}

// wakeMonthlyPaused nudges tasks paused by the monthly cap so they check it again
// (after the cap is raised or turned off).
func (c *Controller) wakeMonthlyPaused() { c.wakeCapPaused("monthly", "") }

// wakeCapPaused does that for the tasks paused at a cap of this kind, in this project when one is given.
func (c *Controller) wakeCapPaused(kind, project string) {
	c.holds.wake()
	c.mu.Lock()
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		ch, hit := t.resume, t.Status == "paused_cap" && (t.CapKind == kind || t.waitsAtLocked(kind)) && (project == "" || t.ProjectID == project)
		if hit {
			t.capWokenTo = t.capSeq // every call that waits now is woken by this (passResume)
		}
		t.mu.Unlock()
		if hit && ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

// ---------- page ----------

type spendDayView struct {
	Day        int     `json:"day"`
	Claude     float64 `json:"claude"`
	OpenRouter float64 `json:"openrouter"`
}

type spendTaskView struct {
	ID string `json:"id"`
	spendTask
}

type spendView struct {
	Month      string          `json:"month"`  // "2026-11"
	Months     []string        `json:"months"` // newest first, always includes the current month
	Total      float64         `json:"total"`
	Claude     float64         `json:"claude"`
	OpenRouter float64         `json:"openrouter"`
	Calls      int             `json:"calls"`
	Tasks      int             `json:"tasks"` // tasks with any cloud cost this month
	Days       []spendDayView  `json:"days"`  // one per day of the month
	Top        []spendTaskView `json:"top"`   // most expensive first, at most 20
	CapUSD     float64         `json:"cap_usd"`
	CapHidden  bool            `json:"cap_hidden,omitempty"` // cap_usd and paused are left out for this person: 0 does not mean that there is no cap
	Paused     int             `json:"paused"`               // tasks waiting at the monthly cap
	Current    bool            `json:"current"`
	Local      LocalMonth      `json:"local"`                  // the cluster's own models this month (localusage.go)
	Tokens     []tokenUseView  `json:"tokens,omitempty"`       // use per API token, a person's own or everybody's (token_usage.go)
	TokenSince string          `json:"tokens_since,omitempty"` // the day that count began, when it was during this month
	Energy     *energyView     `json:"energy,omitempty"`       // admins only: the whole cluster's estimated electricity (energy.go)
}

// spendViewFor is the spending page for a month. With a user id (a plain user) it shows only that person's tasks and
// their cloud cost; admins see the whole ledger.
func (c *Controller) spendViewFor(month string, now time.Time, forUser ...string) spendView {
	cur := monthKey(now)
	if month == "" {
		month = cur
	}
	v := spendView{Month: month, Current: month == cur, Days: []spendDayView{}, Top: []spendTaskView{}}
	c.mu.Lock()
	v.CapUSD = c.settings.MonthlyCapUSD
	tasks := make([]*Task, 0, len(c.tasks))
	mine := map[string]bool{} // for one person's view: the ids of their tasks
	for _, t := range c.tasks {
		tasks = append(tasks, t)
		if len(forUser) > 0 && forUser[0] != "" && owns(forUser[0], t.Owner) {
			mine[t.ID] = true
		}
	}
	c.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		if t.Status == "paused_cap" && t.CapKind == "monthly" {
			v.Paused++
		}
		t.mu.Unlock()
	}
	first, err := time.ParseInLocation("2006-01", month, now.Location())
	if err != nil {
		first, v.Month, v.Current = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()), cur, true
	}
	ndays := first.AddDate(0, 1, -1).Day()
	l := c.spendLedger()
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := map[string]bool{cur: true}
	v.Months = append(v.Months, cur)
	keys := make([]string, 0, len(l.Months))
	for k := range l.Months {
		keys = append(keys, k)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(keys)))
	for _, k := range keys {
		if !seen[k] {
			seen[k] = true
			v.Months = append(v.Months, k)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(v.Months)))
	m := l.Months[v.Month]
	for d := 1; d <= ndays; d++ {
		dv := spendDayView{Day: d}
		if m != nil {
			if x := m.Days[fmt.Sprintf("%02d", d)]; x != nil {
				dv.Claude, dv.OpenRouter = x.Claude, x.OpenRouter
				v.Calls += x.Calls
			}
		}
		v.Claude += dv.Claude
		v.OpenRouter += dv.OpenRouter
		v.Days = append(v.Days, dv)
	}
	v.Total = v.Claude + v.OpenRouter
	if len(forUser) > 0 && forUser[0] != "" {
		// One person's view: their tasks only, with no cap or per-day figures (those are the cluster's).
		v.Total, v.Claude, v.OpenRouter, v.Calls, v.CapUSD, v.Paused = 0, 0, 0, 0, 0, 0
		v.CapHidden = true
		for i := range v.Days {
			v.Days[i].Claude, v.Days[i].OpenRouter = 0, 0
		}
		if m != nil {
			for id, ts := range m.Tasks {
				// An entry with an owner is theirs by that; older ones fall back to the task that still exists.
				theirs := mine[id]
				if ts.Owner != "" {
					theirs = owns(forUser[0], ts.Owner)
				}
				if ts.USD <= 0 || !theirs {
					continue
				}
				v.Tasks++
				v.Calls += ts.Calls
				v.Total += ts.USD
				claude, openrouter := ts.spendSplit()
				v.Claude += claude
				v.OpenRouter += openrouter
				v.Top = append(v.Top, spendTaskView{ID: id, spendTask: *ts})
			}
		}
	} else if m != nil {
		for id, ts := range m.Tasks {
			if ts.USD <= 0 {
				continue
			}
			v.Tasks++
			v.Top = append(v.Top, spendTaskView{ID: id, spendTask: *ts})
		}
	}
	sort.Slice(v.Top, func(i, j int) bool {
		if v.Top[i].USD != v.Top[j].USD {
			return v.Top[i].USD > v.Top[j].USD
		}
		return v.Top[i].ID < v.Top[j].ID
	})
	if len(v.Top) > 20 {
		v.Top = v.Top[:20]
	}
	if len(forUser) == 0 || forUser[0] == "" {
		v.Local = c.localUsage().month(v.Month, ndays)
	}
	return v
}

func (c *Controller) handleSpending(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, c.spendPage(c.me(r), r.URL.Query().Get("month")))
}

// spendPage is everything the Usage page shows a person.
func (c *Controller) spendPage(me *User, month string) spendView {
	uid := ""
	if !me.isAdmin() {
		uid = me.ID
	}
	v := c.spendViewFor(month, time.Now(), uid)
	if me.isAdmin() {
		v.Energy = c.energyViewFor(v.Month)
	}
	v.Tokens, v.TokenSince = c.tokenUseFor(v.Month, uid)
	return v
}

// handleSpendingCap sets the monthly cap; 0 turns it off.
func (c *Controller) handleSpendingCap(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CapUSD *float64 `json:"cap_usd"`
	}
	if err := readJSONBody(w, r, &req); err != nil || req.CapUSD == nil || *req.CapUSD < 0 || *req.CapUSD > 100000 {
		writeJSON(w, 400, map[string]string{"error": "give a monthly cap in dollars, or 0 to turn it off"})
		return
	}
	if err := c.saveSettings(func(s *Settings) error {
		s.MonthlyCapUSD, s.MonthlyCapAsked = *req.CapUSD, true
		return nil
	}, nil); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.wakeMonthlyPaused()
	writeJSON(w, 200, c.spendPage(c.me(r), ""))
}
