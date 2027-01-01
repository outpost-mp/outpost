package main

// Task HTTP handlers, repo file listing and zip export.
// Split out of tasks.go; see that file for the task model and overview.

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"outpost/internal/llm"
	"outpost/internal/store"
)

type taskSummary struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Status        string     `json:"status"`
	Planner       string     `json:"planner"`
	CostUSD       float64    `json:"cost_usd"`
	CapUSD        float64    `json:"cap_usd"`
	Done          int        `json:"done"`
	Total         int        `json:"total"`
	TestStatus    string     `json:"test_status"`
	Created       time.Time  `json:"created"`
	Ended         *time.Time `json:"ended,omitempty"`
	ResultBytes   int64      `json:"result_bytes"`
	NeedsYou      bool       `json:"needs_you"` // waiting for answers, approval, a higher cap or a resume
	Round         int        `json:"round"`
	ProjectID     string     `json:"project_id,omitempty"`
	ChatID        string     `json:"chat_id,omitempty"` // the conversation that started it
	Updated       time.Time  `json:"updated"`
	Pinned        bool       `json:"pinned,omitempty"`
	GroupID       string     `json:"group_id,omitempty"`
	AutoResume    bool       `json:"auto_resume,omitempty"` // interrupted, resuming on its own once its node is back
	ProjectPaused bool       `json:"project_paused,omitempty"`
	ReadingPull   bool       `json:"reading_pull,omitempty"` // while fixing: it reviews its own pull request
	CapKind       string     `json:"cap_kind,omitempty"`     // paused_cap: "monthly", "project", "credit" or "down" (tasks.go)
	// Resolved: marked resolved and nothing happened since (no new message,
	// no later end, not running and not waiting on the person).
	Resolved bool `json:"resolved,omitempty"`
}

func (t *Task) summaryLocked() taskSummary {
	s := taskSummary{ID: t.ID, Title: t.Title, Status: t.Status, Planner: t.Planner, CostUSD: t.CostUSD, CapUSD: t.CapUSD,
		ProjectID: t.ProjectID, ChatID: t.ChatID, Total: len(t.Subtasks), TestStatus: t.TestStatus, Created: t.Created, Ended: t.Ended, ResultBytes: t.ResultBytes, Round: t.Round, Updated: t.Created, Pinned: t.Pinned, GroupID: t.GroupID, AutoResume: t.AutoResume, ProjectPaused: t.ProjectPaused, CapKind: t.CapKind,
		ReadingPull: t.CIBack != nil && t.CIBack.Review}
	switch {
	case t.Status == "interrupted" && t.AutoResume:
		s.NeedsYou = false // resuming on its own
	case t.Status == "awaiting_answers" || t.Status == "awaiting_approval" || t.Status == "paused_cap" || t.Status == "interrupted" && !t.ProjectPaused || t.waitsHeldLocked(),
		t.Status == "queued" && t.FileWait != nil && t.FileWait.PR != "": // a pull request to merge
		s.NeedsYou = true
	default:
		s.NeedsYou = t.hasPendingAsk()
	}
	if n := len(t.Messages); n > 0 {
		s.Updated = t.Messages[n-1].Time
	}
	for _, st := range t.Subtasks {
		if st.Status == "done" {
			s.Done++
		}
	}
	if s.Title == "" {
		s.Title = firstLine(t.Prompt, 80)
	}
	s.Resolved = t.resolvedLocked(s.Updated, s.NeedsYou)
	return s
}

// autoResolveAfter is how long a successful task stays under Idle before it counts as resolved.
const autoResolveAfter = 24 * time.Hour

// resolvedLocked reports whether the resolved mark still holds: a follow-up,
// a retry or anything that needs the person clears it without a write.
func (t *Task) resolvedLocked(updated time.Time, needsYou bool) bool {
	if needsYou {
		return false
	}
	// A task that finished successfully and has been quiet for a day is tidied away on its own,
	// unless the person reopened it by hand. Failed and cancelled tasks wait to be looked at.
	if t.ResolvedAt == nil {
		return !t.KeepOpen && t.Status == "done" && !updated.IsZero() && time.Since(updated) > autoResolveAfter
	}
	switch t.Status {
	case "done", "failed", "cancelled":
	default:
		return false // working, queued or resuming
	}
	if updated.After(*t.ResolvedAt) || (t.Ended != nil && t.Ended.After(*t.ResolvedAt)) {
		return false
	}
	return true
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > max {
		s = s[:cutRune(s, max)] + "…"
	}
	return s
}

// taskSummaries lists the tasks that belong to the user with this id, newest first.
func (c *Controller) taskSummaries(uid string) []taskSummary {
	c.mu.Lock()
	list := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		if owns(uid, t.Owner) {
			list = append(list, t)
		}
	}
	c.mu.Unlock()
	out := make([]taskSummary, 0, len(list))
	for _, t := range list {
		t.mu.Lock()
		out = append(out, t.summaryLocked())
		t.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b taskSummary) int { return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(a.ID, b.ID)) })
	return out
}

func (c *Controller) getTask(id string) *Task {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tasks[id]
}

func (c *Controller) handleListTasks(w http.ResponseWriter, r *http.Request) {
	writeJSONIfNew(w, r, c.taskSummaries(c.me(r).ID)) // a page asks for it each time it is opened
}

func (c *Controller) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	req, files, err := readCreateRequest(w, r)
	if err != nil || strings.TrimSpace(req.Prompt) == "" {
		msg := "write what the task should do first"
		if err != nil {
			msg = err.Error()
		}
		writeJSON(w, 400, map[string]string{"error": msg})
		return
	}
	opt := createOpts{Owner: c.me(r).ID}
	opt.Via, _ = r.Context().Value(msgViaKey{}).(string)
	if viaMCP(r.Context()) {
		opt.Written = true // an MCP client's model wrote the request: its links are not read before the plan is approved
	}
	t, code, err := c.createTask(req, files, opt)
	if err != nil {
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"id": t.ID})
}

// createOpts are how a task was started when not by hand.
type createOpts struct {
	Owner      string   // the user who starts it; empty: the project's or the saved task's owner (a schedule), else the admin
	Unattended bool     // a schedule started it: no questions, the plan is approved on its own
	NoPaid     bool     // it follows an unattended run: a paid planner is refused, as for Unattended
	Template   string   // the saved task it came from
	FromChat   bool     // the project conversation started it: its first plan starts on its own (autoApproveHold)
	HoldReason string   // when set, the first plan waits for the owner anyway (Task.HoldReason)
	PlanOnly   bool     // the owner asked for a plan: it waits for them (Task.PlanOnly)
	PlanMarked bool     // only the model says that they did (Task.PlanMarked)
	OpenAsk    openHold // the owner still owes an answer (Task.OpenAsk)
	ChatID     string   // the conversation that started it
	Via        string   // the messaging app it was started in (Task.Via)
	Chain      []string // saved tasks already run in this chain (chains.go)
	// Written: a model wrote the request, not the person. Planning then reads only the addresses in it that
	// Known accepts (the person's own, or a search result of that answer); with no Known, none.
	Written bool
	Known   func(key string) bool
}

// createTask starts a task from a request; the int is the HTTP status for an error.
func (c *Controller) createTask(req createReq, files []attachedFile, opt createOpts) (*Task, int, error) {
	req.Project = normProjectID(req.Project) // "inbox" is the unfiled home (projects_inbox.go)
	proj := c.getProject(req.Project)
	owner := opt.Owner
	if owner == "" && opt.Template != "" { // a saved task runs as the person who saved it
		if o, ok := c.ownerOfItem("template", opt.Template); ok {
			owner = ownerID(o)
		}
	}
	if opt.Template != "" && !opt.Written {
		opt.Written, opt.Known = c.templateWritten(opt.Template)
	}
	if req.Project != "" && (proj == nil || (owner != "" && c.projectAccess(owner, proj) == "")) {
		return nil, 404, errors.New(gone("project"))
	}
	if owner == "" && proj != nil {
		owner = proj.Owner
	}
	owner = ownerID(owner)
	// A zip is unpacked over the project's files as it is: chosen bytes at chosen paths, which is a change by
	// hand ("Can edit"), not a task's work. Other attachments stay in the task's own folder.
	if proj != nil && accessRank[c.projectAccess(owner, proj)] < accessRank[shareEdit] {
		for _, f := range files {
			if strings.HasSuffix(strings.ToLower(f.Name), ".zip") {
				return nil, 403, errors.New(msgNeedZipEdit)
			}
		}
	}
	c.mu.Lock()
	set := c.settings
	c.mu.Unlock()
	_, taskInstr, defPlanner := c.prefsFor(owner) // the owner's defaults, else the cluster's (userprefs.go)
	set.DefaultPlanner, set.Instructions = defPlanner, taskInstr
	if proj != nil {
		typed := req.Planner
		req = proj.applyDefaults(req)
		if typed == "" && c.plannerGone(req.Planner) {
			req.Planner = "auto" // the project's own default was a node that has been removed: another node, never a paid default
		}
	}
	askedPlanner, byAuto := req.Planner != "", false
	if req.Planner == "" {
		req.Planner = set.DefaultPlanner
		if c.plannerGone(req.Planner) {
			req.Planner = "auto" // the default was a node that has been removed (or is another cluster's, from a config file)
		}
		// The stock default is Claude, which cannot plan without a key; until one is saved, behave as Auto (a ready
		// node first, then any API key that exists) instead of failing on the first task.
		if (req.Planner == "claude" || req.Planner == "") && c.anthropicKey() == "" {
			req.Planner = "auto_api"
			if opt.Unattended || opt.NoPaid {
				req.Planner = "auto" // a schedule never spends money on its own
			}
		}
	}
	if !askedPlanner && !c.userMayPay(owner) && (isCloudPlanner(req.Planner) || req.Planner == "auto_api") {
		req.Planner = "auto" // no permission for paid models: the default is a node, never an error
	}
	if req.Planner == "auto" || req.Planner == "auto_api" {
		p, err := c.resolveAutoPlanner(req.Planner)
		if err != nil {
			return nil, 409, err
		}
		req.Planner, byAuto = p, true
	}
	if req.ClaudeModel == "" {
		req.ClaudeModel = set.claudeFor(proj.claudeModel())
	}
	if !set.knowsClaude(req.ClaudeModel) {
		req.ClaudeModel = defaultClaudeModel
	}
	if req.ORModel == "" {
		req.ORModel = set.OpenRouterModel
	}
	if req.CapUSD <= 0 {
		req.CapUSD = set.DefaultCapUSD
	}
	// Permission first: an account without it is told so whether or not a key is saved.
	if isCloudPlanner(req.Planner) && !c.userMayPay(owner) {
		return nil, 403, errors.New(msgNoPaid)
	}
	if err := c.checkPlanner(req.Planner, req.ORModel); err != nil {
		return nil, 409, err
	}
	if !isCloudPlanner(req.Planner) {
		req.AfterPlan = "" // a local planner sees the task through
	}
	if err := c.checkAfterPlan(req.AfterPlan); err != nil {
		return nil, 400, err
	}
	if (opt.Unattended || opt.NoPaid) && isCloudPlanner(req.Planner) {
		return nil, 409, errors.New("a scheduled task must use a planner on your nodes, not a paid cloud planner")
	}
	var imgNames []string
	var t *Task
	review := req.Review == nil || *req.Review
	t = &Task{Owner: owner, ProjectID: req.Project, ID: newID("task"), Prompt: strings.TrimSpace(req.Prompt), Planner: req.Planner, AutoPlanner: byAuto, AfterPlan: req.AfterPlan, ClaudeModel: req.ClaudeModel, ORModel: req.ORModel, Review: review,
		Instructions: joinInstructions(set.Instructions, projectInstructions(proj)), Mockup: req.Mockup, TestFirst: req.TestFirst, MaxFix: clampFixRounds(req.FixRounds), TestMinutes: clampTestMinutes(req.TestMinutes), CapUSD: req.CapUSD, Status: "planning", Created: time.Now(), Subtasks: []*SubtaskState{}, Events: []TaskEvent{}, Round: 1,
		NodeLabel: normLabel(req.NodeLabel), Unattended: opt.Unattended, Template: opt.Template, FromChat: opt.FromChat, HoldReason: opt.HoldReason, PlanOnly: opt.PlanOnly, PlanMarked: opt.PlanMarked, OpenAsk: opt.OpenAsk.why, OpenAskPlans: opt.OpenAsk.plans, OpenAskOf: opt.OpenAsk.asked, ChatID: opt.ChatID, Via: opt.Via, Chain: opt.Chain}
	t.dir = filepath.Join(c.tasksDir(), t.ID)
	if proj != nil {
		t.repo = proj.repoDir()
		t.Seeded = len(listRepo(t.repo)) > 0
		proj.mu.Lock()
		if proj.GitTasks && proj.GitURL != "" {
			t.repo, t.GitBranch, t.GitBase = "", taskBranch(t.Prompt, t.ID), proj.GitBase // its copy is made before it is planned (prepareTree)
		}
		proj.mu.Unlock()
	}
	if err := c.canSave("a new task"); err != nil {
		return nil, 507, err
	}
	if err := t.makeDirs(); err != nil {
		return nil, 500, err
	}
	if len(req.Images) > 0 {
		imgs, err := decodeImages(req.Images)
		if err == nil {
			err = c.checkPlannerVision(req.Planner, req.ORModel)
		}
		if err == nil {
			imgNames, err = t.saveImages(imgs)
		}
		if err != nil {
			os.RemoveAll(t.dir)
			return nil, 400, err
		}
	}
	if err := c.applyAttachments(t, files); err != nil {
		os.RemoveAll(t.dir)
		return nil, 400, err
	}
	t.Events = append(t.Events, TaskEvent{Time: time.Now(), Level: "info", Text: "Task created; planning with " + c.plannerLabel(t.Planner, t.ClaudeModel, t.ORModel) + "."})
	t.mu.Lock()
	first := TaskMessage{Role: "user", Kind: "text", Text: t.Prompt, Images: imgNames}
	if opt.Written {
		first.LimitURLs = true
		note := ""
		first.AskURLs, note = splitAskURLs(t.Prompt, opt.Known)
		if note != "" {
			t.Events = append(t.Events, TaskEvent{Time: time.Now(), Level: "info", Text: note})
		}
	}
	t.addMsgLocked(first)
	t.mu.Unlock()
	c.mu.Lock()
	c.tasks[t.ID] = t
	c.mu.Unlock()
	c.startTask(t, c.planTask)
	return t, 200, nil
}

// splitAskURLs are the links in a request a model wrote that planning may open: those the person gave (known), at most
// webMaxURLs. note says which ones it leaves out, for the activity log.
func splitAskURLs(prompt string, known func(string) bool) (ask []string, note string) {
	var strange, over []string
	seen := map[string]bool{}
	for _, raw := range extractURLsMax(prompt, 1000) {
		u, mine := raw, false
		forms := addressForms(raw)
		if strings.HasSuffix(raw, "**") {
			forms = append(forms[1:], raw) // the person may have typed it in bold too, but the page is the one without the marks
		}
		for _, form := range forms {
			if known != nil && known(pageKey(form)) {
				u, mine = form, true
				break
			}
		}
		k := pageKey(u)
		switch {
		case seen[k]:
		case !mine:
			strange = append(strange, u)
		case len(ask) < webMaxURLs:
			ask = append(ask, u)
		default:
			over = append(over, u)
		}
		seen[k] = true
	}
	list := func(urls []string) string {
		n, more := len(urls), ""
		if n > webMaxURLs {
			urls, more = urls[:webMaxURLs], fmt.Sprintf(" and %d more", n-webMaxURLs)
		}
		short := make([]string, len(urls))
		for i, u := range urls {
			short[i] = clip(u, 200)
		}
		return strings.Join(short, ", ") + more
	}
	if len(strange) > 0 {
		note = "A model or an app wrote this request, so planning does not open the links in it that you did not type yourself: " + list(strange) + ". "
	}
	if len(over) > 0 {
		note += fmt.Sprintf("Planning opens at most %d links at a time, so these are left out: %s. ", webMaxURLs, list(over))
	}
	if note != "" {
		note += "To have one read, send it when the plan waits for you, or as a follow-up when the task is done."
	}
	return ask, note
}

// makeDirs creates the task's own folder and its working files folder. For a project task the working files
// are the project's, somewhere else, so the task's own folder (where task.json is saved) must be made by name:
// without it every save failed until a later step happened to create the folder, and a restart lost the task.
func (t *Task) makeDirs() error {
	if err := os.MkdirAll(t.dir, 0o755); err != nil {
		return err
	}
	return os.MkdirAll(t.repoDir(), 0o755)
}

// isCloudPlanner reports whether a planner is billed per call (and so has a cap).
// autoPlanner picks the planner for "Auto": the ready node whose loaded model
// plans best (planner_rank.go), so the choice is stored on the task as a
// concrete node.
func (c *Controller) autoPlanner() (string, error) {
	if w := c.autoNodes(); len(w) > 0 {
		return "node:" + c.calmest(c.bestPlannersFirst(w)), nil
	}
	if err := c.onlyByHand(nil); err != nil {
		return "", err
	}
	return "", errors.New("Auto found no node with a model ready; load a model on a node or pick another planner")
}

// calmest is the first of w (best first), or a node that has the same model loaded and less to do: a task keeps
// its planner, so without this every task planned on the same node, one after the other, however many could do it.
func (c *Controller) calmest(w []string) string {
	c.mu.Lock()
	model := func(id string) string {
		if hb := c.peekLiveLocked(id).hb; hb != nil {
			return hb.LoadedModel
		}
		return ""
	}
	slow := c.slowCopiesLocked(w)
	var same []string
	load, slots := map[string]float64{}, map[string]int{}
	for i, id := range w {
		if _, col, _ := c.healthOf(id); i > 0 && (model(id) != model(w[0]) || slow[id] || col == "red") {
			continue
		}
		same, load[id] = append(same, id), float64(c.peekLiveLocked(id).reserved)
		slots[id] = c.slotsLocked(id)
	}
	c.mu.Unlock()
	for _, id := range same {
		load[id] = (load[id] + float64(c.line.count(id))) / float64(slots[id])
	}
	return slices.MinFunc(same, func(a, b string) int { return cmp.Compare(load[a], load[b]) })
}

// resolveAutoPlanner turns "auto" (local nodes only) or "auto_api" into a
// concrete planner. "auto_api" tries the providers in the order set in Settings
// (default: a ready node, then Claude, then OpenRouter), skipping any that is
// not usable.
func (c *Controller) resolveAutoPlanner(p string) (string, error) {
	if p != "auto_api" {
		return c.autoPlanner()
	}
	c.mu.Lock()
	order := normAutoOrder(c.settings.AutoOrder)
	orModel := c.settings.OpenRouterModel
	c.mu.Unlock()
	for _, who := range order {
		switch who {
		case "local":
			if node, err := c.autoPlanner(); err == nil {
				return node, nil
			}
		case "claude":
			if c.anthropicKey() != "" {
				return "claude", nil
			}
		case "openrouter":
			if c.openRouterKey() != "" && orModel != "" {
				return "openrouter", nil
			}
		}
	}
	return "", errors.New("Auto (local + API) found nothing usable: no node with a model ready, and no Claude or OpenRouter key (see the order in Settings → Tasks)")
}

// plannerGone: the planner is a node this cluster does not have.
func (c *Controller) plannerGone(planner string) bool {
	id, node := strings.CutPrefix(planner, "node:")
	c.mu.Lock()
	defer c.mu.Unlock()
	return node && c.nodes[id] == nil
}

func isCloudPlanner(p string) bool { return p == "claude" || p == "openrouter" }

// checkPlanner checks a planner can be used; orModel is the OpenRouter model
// the task would use.
func (c *Controller) checkPlanner(p, orModel string) error {
	if p == "claude" {
		if c.anthropicKey() == "" {
			return errors.New("no node is online with a model loaded. Add a node on the Nodes page, or pick a node as the planner (a Claude API key in Settings also works)")
		}
		return nil
	}
	if p == "openrouter" {
		if c.openRouterKey() == "" {
			return errors.New("add an OpenRouter API key in Settings, or pick another planner")
		}
		if orModel == "" {
			return errors.New("pick an OpenRouter model in Settings")
		}
		return nil
	}
	id := strings.TrimPrefix(p, "node:")
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.nodes[id]; !ok && strings.HasPrefix(p, "node:") {
		return errors.New("the node picked as the planner has been removed: pick another planner")
	} else if !ok || !strings.HasPrefix(p, "node:") {
		return errors.New("pick Claude, OpenRouter or a node as the planner")
	}
	return nil
}

func (c *Controller) plannerLabel(p, model, orModel string) string {
	if p == "claude" {
		return llm.ClaudeLabel(model)
	}
	if p == "openrouter" {
		return openRouterLabel(orModel)
	}
	id := strings.TrimPrefix(p, "node:")
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[id]; n != nil {
		return "the local model on " + displayName(n)
	}
	return "node " + id
}

type taskDetail struct {
	*Task
	Files         []repoFile    `json:"files"`
	PlannerLabel  string        `json:"planner_label"`
	ClaudeKeySet  bool          `json:"claude_key_set"`
	WorkersOnline int           `json:"workers_online"`
	ExecNodes     int           `json:"exec_nodes"`
	Activity      *actDetail    `json:"activity,omitempty"`
	Estimate      *planEstimate `json:"estimate,omitempty"` // while the plan waits for approval (estimate.go)
}

type repoFile struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

func listRepo(dir string) []repoFile {
	out := []repoFile{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if err == nil && d.Type().IsRegular() { // never a link: it could point outside the folder, and readers would follow it
			rel, _ := filepath.Rel(dir, p)
			info, _ := d.Info()
			var size int64
			if info != nil {
				size = info.Size()
			}
			out = append(out, repoFile{Path: filepath.ToSlash(rel), Bytes: size})
		}
		return nil
	})
	return out
}

func (c *Controller) handleGetTask(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	_ = c.restoreTree(r.Context(), t) // logged; the task stays readable without its files
	workers, execs := c.workerCounts()
	t.mu.Lock()
	b, _ := json.Marshal(t)
	planner, model, orModel, status := t.Planner, t.ClaudeModel, t.ORModel, t.Status
	t.mu.Unlock()
	var est *planEstimate
	if status == "awaiting_approval" {
		est = c.estimatePlan(t)
	}
	// The task was encoded under its lock; the extra fields are added to that
	// object as it is, instead of decoding it into a copy and encoding it again.
	var files []repoFile
	if !c.taskProjectLost(t) { // the files are the project's, which the task's owner may no longer open
		files = listRepo(t.repoDir())
	}
	extra, _ := json.Marshal(taskDetail{Files: files, PlannerLabel: c.plannerLabel(planner, model, orModel),
		ClaudeKeySet: c.anthropicKey() != "", WorkersOnline: workers, ExecNodes: execs, Activity: c.activityFor(t), Estimate: est})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(mergeJSONObjects(b, extra))
}

// mergeJSONObjects joins two encoded JSON objects whose keys do not overlap.
func mergeJSONObjects(a, b []byte) []byte {
	a, b = bytes.TrimSpace(a), bytes.TrimSpace(b)
	if len(b) <= 2 {
		return a
	}
	if len(a) <= 2 {
		return b
	}
	out := make([]byte, 0, len(a)+len(b))
	out = append(out, a[:len(a)-1]...)
	out = append(out, ',')
	return append(out, b[1:]...)
}

func (c *Controller) handleTaskFile(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	p, err := safeJoin(t.repoDir(), r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "that path cannot be used: give one inside the folder, without .. parts"})
		return
	}
	if q := r.URL.Query(); (q.Get("view") != "" || q.Get("text") != "") && q.Get("download") == "" { // the in-app viewer: media, document text

		f, err := os.Open(p)
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": gone("file")})
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || st.IsDir() {
			writeJSON(w, 404, map[string]string{"error": gone("file")})
			return
		}
		if q.Get("text") != "" {
			serveDocText(w, p, f, st.Size())
		} else {
			serveViewable(w, r, p, f, st)
		}
		return
	}
	serveRepoFile(w, r, p)
}

// serveRepoFile answers one file of a task's or project's folder as plain text. With download=1 it is the whole
// file as an attachment, sent from the open file (a picture, archive or data file over maxRepoFileSize used to
// be saved cut off, and was read into memory whole first); without it, it is the text the page shows, which
// ends at maxRepoFileSize.
func serveRepoFile(w http.ResponseWriter, r *http.Request, p string) {
	f, err := os.Open(p)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": gone("file")})
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		writeJSON(w, 404, map[string]string{"error": gone("file")})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store") // the file changes under edits and reruns; never an old copy from the browser
	if r.URL.Query().Get("download") != "" {
		setDownload(w, filepath.Base(p))
		http.ServeContent(w, r, "", st.ModTime(), f)
		return
	}
	_, _ = io.Copy(w, io.LimitReader(f, maxRepoFileSize))
}

func (c *Controller) handleDownloadTask(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	if r.URL.Query().Get("artifacts") != "" { // source plus build outputs, streamed
		items := dirItems(t.repoDir(), "")
		items = append(items, dirItems(t.artifactsDir(), "artifacts/")...)
		name := titleFileName(t.Title)
		if name == "" {
			name = t.ID
		}
		w.Header().Set("Content-Type", "application/zip")
		setDownload(w, name+"-with-artifacts.zip")
		_ = writeZip(w, items)
		return
	}
	zp, name, err := taskResultZip(t)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	setDownload(w, name+".zip")
	http.ServeFile(w, r, zp)
}

// taskResultZip is the zip of the task's files (made on first use) and the name to download it as.
func taskResultZip(t *Task) (path, name string, err error) {
	zp := filepath.Join(t.dir, "result.zip")
	// One at a time: on Windows a zip cannot be opened in the moment another one is put in its place.
	t.zipMu.Lock()
	defer t.zipMu.Unlock()
	// The saved zip is reused only while nothing under the files is newer than
	// it: Undo, a rewind, a picked version, a stopped later round or (in a
	// project) another task change the files without finishing a round.
	// A zip dated in the future (the clock was ahead) says nothing about that.
	if st, err := os.Stat(zp); err != nil || st.ModTime().After(time.Now().Add(time.Minute)) || repoChangedSince(t.repoDir(), st.ModTime()) {
		if err := zipDir(t.repoDir(), zp); err != nil {
			// Another download may have put its zip in place first (on Windows the rename over a
			// file that is being served fails): that one is complete, so use it.
			if _, serr := os.Stat(zp); serr != nil {
				return "", "", err
			}
		}
	}
	t.mu.Lock()
	name = titleFileName(t.Title)
	t.mu.Unlock()
	if name == "" {
		name = t.ID
	}
	return zp, name, nil
}

// repoChangedSince reports whether any file or folder under repo (outside
// .git) was changed at or after since. A folder's time moves when a file in it
// is added, removed or renamed, so deletions count too.
func repoChangedSince(repo string, since time.Time) bool {
	changed := false
	_ = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if info, ierr := d.Info(); ierr == nil && !info.ModTime().Before(since) {
			changed = true
			return filepath.SkipAll
		}
		return nil
	})
	return changed
}

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

// zipDir zips the regular files under src into dst. It writes a temporary file of its own beside dst
// and renames it into place, so two calls for the same dst at once (two downloads) cannot write into
// each other's file: dst is always one call's complete zip.
func zipDir(src, dst string) error {
	f, err := createTemp(filepath.Dir(dst), filepath.Base(dst)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	zw := zip.NewWriter(f)
	err = filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() { // links could point outside the repository
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		hdr := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Deflate}
		if isExec(p) {
			hdr.SetMode(0o755)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		_, err = io.Copy(w, in)
		return err
	})
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := store.RenameOver(tmp, dst); err != nil {
		os.Remove(tmp) // each zip has a name of its own now, so a failed rename would leave one behind every time
		return err
	}
	return nil
}

func (c *Controller) handleApproveTask(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	var req struct {
		CapUSD     float64 `json:"cap_usd"`
		AutoModels bool    `json:"auto_models"` // pick models for each node (tasks_models.go)
		KeepModels bool    `json:"keep_models"` // do not put the previous models back
		ModelCapGB float64 `json:"model_cap_gb"`
		AfterPlan  string  `json:"after_plan"` // who takes over from a paid planner: "auto", "node:<id>", "same" (nobody), "" as the task has it
		Seen       string  `json:"seen"`       // the message id of the plan on the person's screen
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	if req.ModelCapGB < 0 || req.ModelCapGB > 1<<20 {
		writeJSON(w, 400, map[string]string{"error": "the download cap must be 0 or more GB"})
		return
	}
	if t.staleCard("plan", req.Seen) {
		writeJSON(w, 409, map[string]string{"error": msgPlanChanged})
		return
	}
	if req.AfterPlan != afterSame {
		if err := c.checkAfterPlan(req.AfterPlan); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	code, msg := c.approvePlan(t, approveOpts{CapUSD: req.CapUSD, AfterPlan: req.AfterPlan, AutoModels: req.AutoModels, KeepModels: req.KeepModels, ModelCapGB: req.ModelCapGB,
		HeldBlocked: c.heldPlanBlocked(r)}) // heldPlanBlocked is read before t.mu: it takes c.mu
	if code != 200 {
		writeJSON(w, code, map[string]string{"error": msg})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// planApprovedEvent starts the line that a task's conversation gets when a person approves its plan (taskDigest reads it).
const (
	planApprovedEvent = "You approved the plan"
	editedPlanEvent   = "You approved the edited plan."
)

// approvedPlanEvent: a person approved this round's plan. Running a finished plan again does not count: the first build
// of it may have started on its own.
func approvedPlanEvent(text string) bool {
	return text == editedPlanEvent || strings.HasPrefix(text, planApprovedEvent) && !strings.HasPrefix(text, planApprovedEvent+" again")
}

// approveOpts is one approval of a waiting plan.
type approveOpts struct {
	CapUSD      float64 // 0 keeps the task's cap
	AutoModels  bool
	KeepModels  bool
	ModelCapGB  float64
	AfterPlan   string // who takes over from a paid planner; "" leaves it as the task has it
	SameModels  bool   // leave AutoModels, KeepModels and ModelCapGB as the task has them
	HeldBlocked bool   // the caller may not approve a plan that is held for a click (Task.HoldReason)
	OnlyPlan    string // when set, approve only if the waiting plan still has this fingerprint (notify_actions.go)
	Via         string // "" = the web UI or API; otherwise where the approval came from, for the conversation
}

// approvePlan starts a plan that is waiting for approval. It returns 200, or the HTTP status and the reason it refused.
func (c *Controller) approvePlan(t *Task, o approveOpts) (int, string) {
	t.mu.Lock()
	if t.Status != "awaiting_approval" {
		t.mu.Unlock()
		return 409, "this task is not waiting for approval"
	}
	if t.clickHoldLocked() != "" && o.HeldBlocked {
		// The hold asks for a person: a script with an ordinary token must not click it away.
		why := t.heldRefusalLocked()
		t.mu.Unlock()
		return 403, why
	}
	if o.OnlyPlan != "" && planFingerprintLocked(t) != o.OnlyPlan {
		t.mu.Unlock()
		return 409, "the plan changed since this link was made"
	}
	if o.CapUSD > 0 {
		t.CapUSD = o.CapUSD
	}
	t.setAfterPlanLocked(o.AfterPlan)
	now := time.Now()
	t.Approved = &now
	t.Status = "running"
	if !o.SameModels {
		t.AutoModels, t.KeepModels, t.ModelCapGB = o.AutoModels, o.KeepModels, o.ModelCapGB
	}
	t.ModelSwaps = nil // a new round picks again
	ev := planApprovedEvent
	if o.Via != "" {
		ev += " " + o.Via
	}
	paid := isCloudPlanner(t.Planner) && t.AfterPlan == ""
	if paid {
		ev += fmt.Sprintf(" with a %s cap", fmtUSD(t.CapUSD))
	}
	t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: ev + "."})
	capUSD := t.CapUSD
	t.mu.Unlock()
	if paid {
		t.logf("info", "Plan approved with a %s cap.", fmtUSD(capUSD))
	} else {
		t.logf("info", "Plan approved.")
	}
	c.startTask(t, c.execTask)
	c.askKick.fire()
	return 200, ""
}

func (c *Controller) handleReplanTask(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	var req struct {
		Feedback string `json:"feedback"`
		// Another planner makes the plan again: the fields of a new task.
		Planner     string `json:"planner"`
		ClaudeModel string `json:"claude_model"`
		AfterPlan   string `json:"after_plan"`
		Seen        string `json:"seen"` // the message id of the plan on the person's screen
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	if req.Seen != "" && t.staleCard("plan", req.Seen) {
		writeJSON(w, 409, map[string]string{"error": msgPlanChanged})
		return
	}
	t.mu.Lock()
	orModel, owner := t.ORModel, t.Owner
	t.mu.Unlock()
	byAuto := false
	if req.Planner != "" {
		c.mu.Lock()
		set := c.settings
		c.mu.Unlock()
		orModel = firstNonEmpty(orModel, set.OpenRouterModel)
		if req.Planner == "auto" || req.Planner == "auto_api" {
			p, err := c.resolveAutoPlanner(req.Planner)
			if err != nil {
				writeJSON(w, 409, map[string]string{"error": err.Error()})
				return
			}
			req.Planner, byAuto = p, true
		}
		// The same rules as a new task: permission first, for the person asking and for the task's owner.
		if isCloudPlanner(req.Planner) && !(c.userMayPay(c.me(r).ID) && c.userMayPay(owner)) {
			writeJSON(w, 403, map[string]string{"error": msgNoPaid})
			return
		}
		if err := c.checkPlanner(req.Planner, orModel); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		if t.hasRoundImages() {
			if err := c.checkPlannerVision(req.Planner, orModel); err != nil {
				writeJSON(w, 409, map[string]string{"error": err.Error()})
				return
			}
		}
		if !isCloudPlanner(req.Planner) {
			req.AfterPlan = ""
		}
		if err := c.checkAfterPlan(req.AfterPlan); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if req.ClaudeModel != "" && !set.knowsClaude(req.ClaudeModel) {
			writeJSON(w, 400, map[string]string{"error": "this Claude model is not in the list any more: pick another one"})
			return
		}
	}
	t.mu.Lock()
	if t.Status != "awaiting_approval" && t.Status != "failed" {
		t.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "the plan can only be revised before it is approved"})
		return
	}
	t.Feedback = strings.TrimSpace(req.Feedback)
	note := "Revising the plan: " + firstLine(req.Feedback, 200)
	if req.Planner != "" {
		t.Planner, t.AutoPlanner, t.AfterPlan, t.ORModel = req.Planner, byAuto, req.AfterPlan, orModel
		if req.ClaudeModel != "" {
			t.ClaudeModel = req.ClaudeModel
		}
		if t.Feedback == "" {
			t.Feedback = "Make this plan again from the start."
			note = "Making the plan again with another planner."
		}
	}
	if t.Feedback != "" {
		t.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: t.Feedback})
	}
	t.mu.Unlock()
	c.replan(t, note)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	t.mu.Lock()
	cancel := t.cancel
	active := t.Status != "done" && t.Status != "failed" && t.Status != "cancelled"
	if active {
		t.AutoResume = false // a task stopped while waiting to resume stays stopped
	}
	pushTests := t.stopMergedTestsLocked() && !active // active: a new request waits for them
	t.mu.Unlock()
	if pushTests {
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if !active {
		writeJSON(w, 409, map[string]string{"error": "the task has already finished, so there is nothing to stop"})
		return
	}
	if cancel != nil {
		cancel()
	}
	if c.stopReview(t) {
		t.waitStopped()
		c.loanKick.fire()
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	t.setStatus("cancelled")
	t.endReviewOnly()
	c.askKick.fire()
	if !t.running() {
		// Interrupted by a restart, or never started: no run ends that would see to its models (task_loans.go).
		c.settleSwaps(t)
		c.loanKick.fire()
	}
	t.logf("warn", "Cancelled.")
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "You stopped the task. Files written so far are kept; send a message to continue from here."})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	c.deleteTaskNow(t)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// deleteTaskNow removes a task and all it kept. Deleting a project or an account (user_delete.go) ends here too.
func (c *Controller) deleteTaskNow(t *Task) {
	c.forgetTask(t)
	c.noteGoneWork(t)
	c.dropTask(t)
}

// forgetTask takes the task off the list and stops it.
func (c *Controller) forgetTask(t *Task) {
	c.mu.Lock()
	delete(c.tasks, t.ID)
	c.mu.Unlock()
	t.retire()
}

// removeTask is deleteTaskNow for a task whose project goes too.
func (c *Controller) removeTask(t *Task) {
	c.forgetTask(t)
	c.dropTask(t)
}

// dropTask deletes what is kept of a task that was stopped.
func (c *Controller) dropTask(t *Task) {
	c.dropTree(t)
	removeForGood(t.dir)
	c.dropTaskShares(t.ID) // taskshare.go: its read-only links stop working
	c.forgetJobs(t.ID)     // no job record names it on the Nodes page (forget.go); before the spending, which looks
	c.spendDeleted(t.ID)   // its cost stays on the Spending page, marked deleted and without its title
	c.forgetNotices(t.ID)  // and no notification names it any longer
	c.askKick.fire()       // a task may have waited for its plan (project_open_ask_look.go)
	c.loanKick.fire()      // nodes that ran a model for it get their own back (task_loans.go)
}

const maxTaskTitle = 120

// handleTaskCap changes what a task may spend on a cloud model. A task paused at that cap goes on with Resume, which
// takes the new cap itself (handleResumeTask): changed here it would stay asleep under a cap it no longer passes.
func (c *Controller) handleTaskCap(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		CapUSD float64 `json:"cap_usd"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&req); err != nil || !(req.CapUSD > 0) || req.CapUSD > 100000 {
		writeJSON(w, 400, map[string]string{"error": "the cap must be more than 0 and at most 100000 dollars"})
		return
	}
	t.mu.Lock()
	// When it shows another pause (the monthly cap, no credit), a call that also waits here wakes with that Resume.
	if t.Status == "paused_cap" && t.CapKind == "" {
		t.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this task is paused at its cap: raise it with Raise cap and continue"})
		return
	}
	was := t.CapUSD
	t.CapUSD = req.CapUSD
	t.saveLocked()
	t.mu.Unlock()
	c.holds.wake() // a call waiting for another to end may have room now
	t.logf("info", "Spending cap changed from %s to %s.", fmtUSD(was), fmtUSD(req.CapUSD))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleTaskMeta renames, pins or resolves a task. Either field may be left out. An
// empty title is refused; the planner never overwrites a title that is set.
func (c *Controller) handleTaskMeta(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Title    *string `json:"title"`
		Pinned   *bool   `json:"pinned"`
		Resolved *bool   `json:"resolved"`
		Group    *string `json:"group"` // sidebar group id; "" takes the task out of its group
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.Group != nil && *req.Group != "" && !c.groupExists(c.me(r).ID, *req.Group) {
		writeJSON(w, 400, map[string]string{"error": gone("group")})
		return
	}
	var title string
	if req.Title != nil {
		title = strings.Join(strings.Fields(*req.Title), " ")
		if title == "" {
			writeJSON(w, 400, map[string]string{"error": "the name cannot be empty: type one"})
			return
		}
		if r := []rune(title); len(r) > maxTaskTitle {
			title = string(r[:maxTaskTitle])
		}
	}
	t.mu.Lock()
	if req.Title != nil {
		t.Title = title
	}
	if req.Pinned != nil {
		t.Pinned = *req.Pinned
	}
	if req.Group != nil {
		t.GroupID = *req.Group
	}
	if req.Resolved != nil {
		if *req.Resolved {
			now := time.Now()
			t.ResolvedAt = &now
			t.KeepOpen = false
		} else {
			t.ResolvedAt = nil
			t.KeepOpen = true
		}
	}
	t.saveLocked()
	s := t.summaryLocked()
	t.mu.Unlock()
	if req.Title != nil {
		c.spendRename(t.ID, title)
	}
	writeJSON(w, 200, s)
}

// handleResumeTask continues a paused task (after raising the cap or switching
// to a local planner) or restarts an interrupted/failed one where it stopped.
func (c *Controller) handleResumeTask(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	var req struct {
		CapUSD  float64 `json:"cap_usd"`
		Planner string  `json:"planner"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	if req.Planner != "" {
		t.mu.Lock()
		orModel, owner := t.ORModel, t.Owner
		t.mu.Unlock()
		if orModel == "" {
			c.mu.Lock()
			orModel = c.settings.OpenRouterModel
			c.mu.Unlock()
		}
		// The same rule as a new task: a paid planner needs the permission, for the person asking and for
		// the task's owner (whose task spends). Checked before the planner itself, as there.
		if isCloudPlanner(req.Planner) && !(c.userMayPay(c.me(r).ID) && c.userMayPay(owner)) {
			writeJSON(w, 403, map[string]string{"error": msgNoPaid})
			return
		}
		if err := c.checkPlanner(req.Planner, orModel); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
	}
	var defaultOR string
	if req.Planner == "openrouter" {
		c.mu.Lock()
		defaultOR = c.settings.OpenRouterModel
		c.mu.Unlock()
	}
	t.mu.Lock()
	pid := t.ProjectID
	t.mu.Unlock()
	paused := c.projectPaused(pid)
	t.mu.Lock()
	status, from, ch := t.Status, t.PausedFrom, t.resume
	if paused && (status == "paused_cap" || t.ProjectPaused) {
		t.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": msgProjectPaused})
		return
	}
	switch status {
	case "paused_cap", "interrupted", "failed":
		// The cap and the planner change only when the task really resumes: a refused request changes nothing.
		if req.CapUSD > 0 {
			t.CapUSD = req.CapUSD
		}
		if req.Planner != "" {
			if t.Planner, t.AutoPlanner = req.Planner, false; !isCloudPlanner(req.Planner) {
				t.AfterPlan = ""
			}
			if req.Planner == "openrouter" && t.ORModel == "" {
				t.ORModel = defaultOR
			}
		}
		t.saveLocked()
	}
	if status == "paused_cap" {
		// Every call that waits now is woken by this Resume, also when the wake-up below finds one still on its way
		// to a call from the Resume before and is dropped: the calls pass that one on to all of them (passResume).
		t.capWokenTo = t.capSeq
	}
	t.mu.Unlock()
	switch status {
	case "paused_cap":
		if ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	case "interrupted", "failed":
		c.restartTask(t, status, from, "Resumed.")
	default:
		writeJSON(w, 409, map[string]string{"error": "this task is not paused or interrupted"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// restartTask moves an interrupted or failed task back to where it stopped and
// starts it again; note is what the thread shows.
func (c *Controller) restartTask(t *Task, status, from, note string) {
	t.endTry()
	t.mu.Lock()
	t.Error = ""
	from = t.resumeFromLocked(status, from)
	t.PausedFrom = ""
	t.AutoResume = false
	if from == "planning" {
		t.carryRequestLocked()
	}
	if status == "failed" {
		t.CIFixRun = 0 // as in handleRerunPlan; an interrupted CI fix goes on as one
	}
	if status == "failed" && from == "running" {
		// Try again: failed subtasks run again instead of staying failed.
		if n := t.resetFailedSubtasksLocked(); n > 0 {
			note = "Trying again: " + countOf(n, "failed subtask") + " run again; finished ones are kept."
		}
	}
	t.mu.Unlock()
	switch from {
	case "planning":
		t.setStatus("planning")
		c.startTask(t, c.planTask)
	case "awaiting_approval":
		t.setStatus("awaiting_approval")
	default:
		t.setStatus("running")
		t.mu.Lock()
		t.goOn = true // an agent that asked something before a restart goes on from there
		t.mu.Unlock()
		c.startTask(t, c.execTask)
	}
	t.mu.Lock()
	held := t.ProjectPaused
	t.mu.Unlock()
	if held {
		return // its project is paused: the thread says so already
	}
	t.logf("info", "%s", note)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: note})
}

// resumeFromLocked says which step a restarted task goes back to. from is the
// saved PausedFrom. "paused_cap" is what loadTasks records for a task that was
// waiting at a cap when the controller restarted: where the pause came from is
// lost, so it is worked out like an unknown origin. t.mu is held.
func (t *Task) resumeFromLocked(status, from string) string {
	wasCap := from == "paused_cap"
	if from != "" && !wasCap && status != "failed" {
		return from
	}
	switch {
	case t.Plan == nil:
		return "planning"
	case t.Approved == nil && (wasCap || status == "failed") && t.changeAskedLocked():
		return "planning" // paused or failed while revising the plan: the old plan was never approved
	case t.Approved == nil:
		return "awaiting_approval"
	}
	return "running"
}

// changeAskedLocked reports whether the person wrote something that the planner has not answered yet: event lines, the
// error that ended the try and files edited by hand are passed over. t.mu is held.
func (t *Task) changeAskedLocked() bool {
	for i := len(t.Messages) - 1; i >= 0; i-- {
		m := t.Messages[i]
		if m.Superseded || m.Role == "event" || m.Kind == "error" || m.Kind == "hand_edit" {
			continue
		}
		return m.Role == "user"
	}
	return false
}

// carryRequestLocked is for planning again after files were edited by hand. Those edits are a round of their own
// without a request, so the newest request is asked again in a new round; planned in the edits' round, it would be only
// one of the "earlier requests". t.mu is held.
func (t *Task) carryRequestLocked() {
	from := 0
	for _, m := range t.Messages {
		if m.Role == "user" && !m.Superseded && (m.Kind == "text" || m.Kind == "answers") {
			from = m.Round
		}
	}
	if from == 0 || from == t.Round {
		return
	}
	var texts, own, images []string
	var urls [][]string
	var quotes []reviewQuote
	limit, mixed := false, false
	for _, m := range t.Messages {
		if m.Round == from && m.Role == "user" && !m.Superseded && (m.Kind == "text" || m.Kind == "answers") {
			texts, images = append(texts, m.Text), append(images, m.Images...)
			quotes = append(quotes, m.Quotes...)
			if m.LimitURLs { // a request a model wrote keeps its limit on which links are read
				limit, urls, own = true, append(urls, m.AskURLs), append(own, m.ownWords())
			} else {
				own = append(own, m.ownWords())
				mixed = mixed || m.Mixed
				urls = append(urls, extractURLs(m.Text))
			}
		}
	}
	t.Round++
	carried := TaskMessage{Role: "user", Kind: "text", Text: strings.Join(texts, "\n\n"), Images: images, Mixed: mixed, Quotes: quotes}
	if limit || mixed {
		carried.Own = strings.TrimSpace(strings.Join(own, "\n\n"))
	}
	if limit {
		carried.LimitURLs, carried.AskURLs = true, newestURLs(urls)
	}
	t.addMsgLocked(carried)
}

func (c *Controller) startTask(t *Task, fn func(ctx context.Context, t *Task)) {
	t.mu.Lock()
	owner := t.Owner
	if !t.goOn && t.closeKeptLocked() { // other work than what asked
		t.saveLocked()
	}
	t.goOn = false
	t.mu.Unlock()
	if lost, off := c.taskProjectLost(t), c.accountOff(owner); lost || off { // every round starts here, also a queued or resumed one: see projectlost.go
		why := "the task's owner no longer has access to its project"
		if off {
			why = "the task's owner's account is switched off"
		}
		t.setStatus("cancelled")
		t.logf("warn", "Not started: %s.", why)
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Not started: " + why + "."})
		return
	}
	if c.holdForProject(t) {
		c.loanKick.fire()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	ctx = asUser(withCacheScope(ctx, t.ID), t.Owner)
	t.mu.Lock()
	if t.deleted { // a request that found the task just before it was deleted: nothing would stop this run
		t.mu.Unlock()
		cancel()
		return
	}
	if t.cancel != nil {
		t.cancel()
	}
	t.stopMergedTestsLocked() // this request's own push takes that work along
	t.cancel = cancel
	t.ProjectPaused = false
	t.runStarted = time.Now()
	t.resume = make(chan struct{}, 1)
	done := make(chan struct{})
	t.done = done
	t.mu.Unlock()
	// The right may have ended between the check above and now, after stopWorkOf looked at this task: check
	// again now that stopWorkOf would find this run's cancel.
	if c.taskProjectLost(t) || c.accountOff(owner) {
		cancel()
	}
	go func() {
		defer c.loanKick.fire() // after done is closed: a task that has ended gives its nodes back (task_loans.go)
		defer close(done)
		defer func() {
			// A task's run ends alone after a fault (crash.go): a restart could start it again, and it would fail
			// again. crashSurvived ends the program after all if the fault left the task's lock or a big one held.
			if p := recover(); p != nil {
				c.crashSurvived("task "+t.ID, p, &t.mu)
				cancel() // its subtasks may still run: they stop too
				t.mu.Lock()
				t.Error = crashMsg(p)
				t.mu.Unlock()
				t.setStatus("failed")
			}
			t.mu.Lock()
			if closed := taskEnded(t.Status) && t.closeKeptLocked(); taskEnded(t.Status) && !t.deleted && (t.settleSubtasksLocked() || closed) { // stopped or failed with subtasks under way (tasks_rerun.go)
				t.saveLocked()
			}
			t.mu.Unlock()
			c.closeCacheScope(t.ID) // nodes delete this task's build cache
		}()
		fn(ctx, t)
	}()
}
