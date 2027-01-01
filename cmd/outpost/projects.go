package main

// Projects (roadmap row 11).
//
// A project is a folder of files that outlives any one task, plus defaults for the tasks
// started in it. On disk (inside the controller data dir, included in backups):
//
//	projects/<id>/project.json   the Project record below (git secrets encrypted with secret.key)
//	projects/<id>/repo/          the project's current files (a git working tree when GitURL is set)
//
// A task with ProjectID set uses projects/<id>/repo as its repo, so it starts from the project's
// current files and writes straight into them; Task.dir still holds its conversation and
// result.zip. Only one task per project executes at a time: later ones wait in the "queued"
// status, because two tasks writing the same files would clobber each other. Planning is not
// queued (it only reads). After a task finishes "done", a git project commits the round
// (see projects_git.go).
//
// Existing tasks need no migration: Task.ProjectID is empty ("unfiled") and they keep their own
// <task>/repo. A task whose project was deleted becomes unfiled on load. Deleting a project
// deletes its tasks too (handleDeleteProject).
//
// Schema version 1. The large codebase index lives under projects/<id>/ next to repo/.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"outpost/internal/store"
)

const projectSchema = 1

// Project is the persisted record. Secrets are stored encrypted and never sent to the browser.
type Project struct {
	Schema  int       `json:"schema"`
	Owner   string    `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin (users.go)
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`

	Imported string `json:"imported,omitempty"` // the key of a project that came from another AI app (import_apps.go)

	// A paused project starts nothing (project_pause.go). paused mirrors PausedAt, to be read under no lock.
	PausedAt time.Time `json:"paused_at,omitzero"`
	PausedBy string    `json:"paused_by,omitempty"`
	paused   atomic.Bool

	// Defaults for tasks started in the project (a request may still override them).
	Planner     string `json:"planner,omitempty"`
	ClaudeModel string `json:"claude_model,omitempty"` // "" follows the model in Settings
	// MonthlyCapUSD caps what the project's paid calls cost in a month, beside the cap in Settings; 0 = none of its own.
	MonthlyCapUSD float64 `json:"monthly_cap_usd,omitempty"`
	Review        *bool   `json:"review,omitempty"`
	// SetupCommand runs in a task's copy before its commands and tests, such as fetching dependencies.
	SetupCommand string `json:"setup_command,omitempty"`
	TestCommand  string `json:"test_command,omitempty"`
	// FormatCommand is a format or lint check (for example `test -z "$(gofmt -l .)"`) run before the
	// tests; a non-zero exit counts as a failing test run, so the fix rounds see its output.
	FormatCommand string `json:"format_command,omitempty"`
	// AgentCommands is what the agent may run on a node: "" runs everything and flags risky commands
	// (the default), "ask_risky" asks before a risky one, "ask_all" asks before every command (agent_risk.go).
	AgentCommands string `json:"agent_commands,omitempty"`
	FixRounds     int    `json:"fix_rounds,omitempty"`   // fix rounds after failing tests; 0 = default (3)
	TestMinutes   int    `json:"test_minutes,omitempty"` // time limit for one test run; 0 = default (10)
	CIFixLimit    int    `json:"ci_fix_limit,omitempty"` // fix attempts after failing CI checks; 0 = maxCIFixes
	NodeLabel     string `json:"node_label,omitempty"`   // tasks run only on nodes with this label; "" = any node
	// Instructions are this project's standing rules, added after the ones in
	// Settings for every task started in the project.
	Instructions string `json:"instructions,omitempty"`
	// InstrOthers: some of them may be the words of somebody other than the owner, or of a program (instrWrittenLocked).
	InstrOthers bool `json:"instructions_by_others,omitempty"`
	// Suggestions are rules proposed after failed tasks (project_suggest.go).
	Suggestions []ProjectSuggestion `json:"suggestions,omitempty"`
	// Pinned projects are listed in the sidebar under Projects.
	Pinned bool `json:"pinned,omitempty"`
	// StashID is the project's own stash (stash_project.go), made when first opened.
	StashID string `json:"stash_id,omitempty"`
	// ConvChatID is the chat the project's conversation lives in (chat_project.go): the old single
	// conversation (chat.json) copied into a Chat, or one made on first use.
	ConvChatID string `json:"conv_chat_id,omitempty"`
	// Members are the people the project is shared with (projectshare.go); MemberChats is each one's own
	// project conversation, so conversations stay private to the person who had them.
	Members     []ProjectMember   `json:"members,omitempty"`
	MemberChats map[string]string `json:"member_chats,omitempty"`
	// Events are short notices about changes to the project (projects_events.go).
	Events []ProjectEvent `json:"events,omitempty"`
	// HandSaved is when a person last saved a file from the preview panel over the project's copy, by path. No kept
	// copy of a task holds that content, so putting files back asks first (tasks_putback.go).
	HandSaved map[string]time.Time `json:"hand_saved,omitempty"`
	// GoneWork is when tasks that are deleted now last wrote a file that a task still here had written before, by path
	// (noteGoneWork).
	GoneWork map[string]time.Time `json:"gone_work,omitempty"`

	// Git. GitURL empty = a plain folder project.
	GitURL      string `json:"git_url,omitempty"`
	GitBranch   string `json:"git_branch,omitempty"` // branch each round is committed to
	GitBase     string `json:"git_base,omitempty"`   // the branch new work starts from and pull requests go to: chosen, else the remote's default branch, found at clone time
	GitUser     string `json:"git_user,omitempty"`   // HTTPS user name; default x-access-token
	GitTokenEnc string `json:"git_token_enc,omitempty"`
	GitKeyEnc   string `json:"git_ssh_key_enc,omitempty"`
	GitPush     bool   `json:"git_push,omitempty"` // push after each round
	GitPR       bool   `json:"git_pr,omitempty"`   // open a pull request after pushing (projects_hosts.go)
	// GitTasks: every new task works in files of its own, on a branch of its own from the newest GitBase (projects_trees.go).
	GitTasks bool `json:"git_tasks,omitempty"`
	// Finish: the owner lets Outpost merge the pull requests of their tasks by itself (projects_finish.go).
	Finish *finishGrant `json:"finish,omitempty"`
	// GitParked is the branch the project's own files were on before they began to follow GitBase.
	GitParked string `json:"git_parked,omitempty"`
	LastPush  string `json:"last_push,omitempty"`
	LastPR    string `json:"last_pr,omitempty"`

	// A repository being connected (projects_connect.go), under mu and not saved: whether its clone is running, and why
	// the last one failed. The settings window and the chats say so; GitURL is only set once the files are in place.
	connecting bool
	connectErr string

	dir   string
	slot  chan struct{} // holds a token while a task executes in the project's files
	gitMu sync.Mutex    // one git command at a time that changes what the tasks' copies share; taken after a slot and before mu
	mu    sync.Mutex
}

func (p *Project) repoDir() string { return filepath.Join(p.dir, "repo") }

func (c *Controller) projectsDir() string { return filepath.Join(c.dataDir, "projects") }

func (p *Project) save() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, _ := json.MarshalIndent(p, "", "  ")
	path := filepath.Join(p.dir, "project.json")
	before, _ := os.ReadFile(path)
	err := writeFileAtomicBackup(path, b, 0o600)
	if err == nil && secretDropped(before, b) {
		refreshCopy(path) // a removed git token or deploy key must not stay in the copy of the save before
	}
	return err
}

func (c *Controller) loadProjects() {
	c.projects = map[string]*Project{}
	entries, _ := os.ReadDir(c.projectsDir())
	for _, e := range entries {
		dir := filepath.Join(c.projectsDir(), e.Name())
		p := &Project{}
		if !e.IsDir() || beingRemoved(e.Name()) {
			continue
		}
		file := filepath.Join(dir, "project.json")
		err := c.loadItem(func() string { return "project " + p.Name }, file, func(b []byte) error { *p = Project{}; return json.Unmarshal(b, p) })
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			// Its files, tasks and chats are all still there, and without a project nobody could get at them.
			p = &Project{Schema: projectSchema, ID: e.Name(), Name: "Recovered project " + e.Name()[max(0, len(e.Name())-4):], Created: time.Now()}
			if fi, err := os.Stat(file); err == nil {
				p.Created = fi.ModTime()
			}
			c.noteLost("project "+e.Name(), file, err, "It is listed as \""+p.Name+"\" with its files, tasks and chats, and with default settings; only the admin sees it until it is shared again.")
			p.dir = dir
			os.Remove(filepath.Join(dir, "skills.json")) // approved by its owner, who may be somebody else than who has it now
			if err := p.save(); err != nil {
				log.Printf("project %s: %v", p.ID, explainErr(err))
			}
		} else if err != nil || p.ID != e.Name() {
			continue
		}
		p.dir, p.slot = dir, make(chan struct{}, 1)
		p.paused.Store(!p.PausedAt.IsZero())
		store.FinishSwap(p.repoDir())
		if n := dropGitLocks(p.repoDir()); n > 0 { // does nothing after an update in place, see there
			log.Printf("project %s: removed %d lock file(s) that a git command left behind when it was cut off", p.ID, n)
		}
		if p.GitURL != "" {
			if n := flattenRepoLinks(p.repoDir()); n > 0 {
				log.Printf("project %s: %d link(s) in its cloned repository are now plain files, as git keeps them when links are off", p.ID, n)
			}
		}
		c.projects[p.ID] = p
	}
}

func (c *Controller) getProject(id string) *Project {
	if id == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.projects[id]
}

// applyDefaults fills a new-task request from the project's defaults.
func (p *Project) applyDefaults(req createReq) createReq {
	p.mu.Lock()
	defer p.mu.Unlock()
	if req.Planner == "" {
		req.Planner = p.Planner
	}
	if req.Review == nil {
		req.Review = p.Review
	}
	if req.FixRounds == 0 {
		req.FixRounds = p.FixRounds
	}
	if req.TestMinutes == 0 {
		req.TestMinutes = p.TestMinutes
	}
	if req.NodeLabel == "" {
		req.NodeLabel = p.NodeLabel
	}
	return req
}

// checkProjectModel refuses a Claude model that is not on the list. was, the one already saved, stays savable after
// Anthropic stops offering it: the project's work then uses the model in Settings (claudeFor).
func (c *Controller) checkProjectModel(model *string, was string) error {
	if model == nil {
		return nil
	}
	m := strings.TrimSpace(*model)
	c.mu.Lock()
	defer c.mu.Unlock()
	if m != "" && m != was && !c.settings.knowsClaude(m) {
		return errors.New("this Claude model is not in the list: pick another one")
	}
	return nil
}

// claudeModel is the project's own Claude model, "" when it follows Settings. p may be nil.
func (p *Project) claudeModel() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ClaudeModel
}

// projectFormatCommand is the project's format or lint check, "" when it has none.
func (c *Controller) projectFormatCommand(t *Task) string {
	p := c.getProject(t.ProjectID)
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.FormatCommand
}

func (c *Controller) projectTestCommand(t *Task) string {
	p := c.getProject(t.ProjectID)
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.TestCommand
}

func (c *Controller) projectSetupCommand(t *Task) string {
	p := c.getProject(t.ProjectID)
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.SetupCommand
}

// execTask runs a task's execution phase. Tasks that work in the project's files take the project's slot
// first, so one runs at a time; a task with files of its own waits for no other. A finished round is then committed (and pushed) before the slot is freed.
func (c *Controller) execTask(ctx context.Context, t *Task) {
	p := c.getProject(t.ProjectID)
	if p == nil {
		c.runWithTaskModels(ctx, t)
		return
	}
	if t.GitBranch != "" && !c.waitForFiles(ctx, p, t) {
		return
	}
	slot := c.taskSlot(t)
	select {
	case slot <- struct{}{}:
	default:
		if t.GitBranch != "" { // only its own last run, which is ending
			select {
			case slot <- struct{}{}:
			case <-ctx.Done():
				return
			}
			break
		}
		t.setStatus("queued")
		t.logf("info", "Waiting: another task in project %q is not finished. It is working, or it waits for a person.", p.Name)
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Another task in this project is not finished: it is still working, or it needs you (an answer, or Resume at its spending cap). This one starts when it finishes."})
		select {
		case slot <- struct{}{}:
		case <-ctx.Done():
			return
		}
		if ctx.Err() != nil {
			<-slot
			return
		}
		if !t.statusUnlessStopped(ctx, "running") {
			<-slot
			return
		}
	}
	t.setHoldsProject(true)
	defer func() {
		if p := recover(); p != nil {
			defer crashAfterCleanup("execTask", p)()
		}
		t.setHoldsProject(false)
		<-slot
	}()
	if t.GitBranch != "" && t.waitedForFiles() {
		c.updateTree(ctx, p, t) // with what the other task brought into the base branch
		if ctx.Err() != nil {
			return
		}
		t.mu.Lock()
		t.FilesWaited = 0
		t.saveLocked()
		t.mu.Unlock()
	}
	if t.GitBranch == "" {
		if err := c.unpark(ctx, p); err != nil {
			c.failTask(t, err)
			return
		}
		if p.GitURL != "" {
			p.gitMu.Lock()
			c.dropMerge(ctx, p, t)
			p.gitMu.Unlock()
		}
	}
	c.runWithTaskModels(ctx, t)
	t.mu.Lock()
	done := t.Status == "done"
	t.mu.Unlock()
	if done && p.GitURL != "" {
		if !c.exportRound(t, p) {
			c.watchAgain(t, p)
		}
	}
}

func (t *Task) setHoldsProject(on bool) {
	t.mu.Lock()
	t.holdsProject = on
	t.mu.Unlock()
}

// ---------- HTTP ----------

type projectView struct {
	ID            string              `json:"id"`
	Name          string              `json:"name"`
	Created       time.Time           `json:"created"`
	Planner       string              `json:"planner"`
	ClaudeModel   string              `json:"claude_model"`
	MonthlyCapUSD float64             `json:"monthly_cap_usd"`
	MonthSpentUSD float64             `json:"month_spent_usd"`
	Review        *bool               `json:"review"`
	SetupCommand  string              `json:"setup_command"`
	TestCommand   string              `json:"test_command"`
	FormatCommand string              `json:"format_command"`
	AgentCommands string              `json:"agent_commands"`
	FixRounds     int                 `json:"fix_rounds"`
	TestMinutes   int                 `json:"test_minutes"`
	CIFixLimit    int                 `json:"ci_fix_limit"`
	NodeLabel     string              `json:"node_label"`
	Instr         string              `json:"instructions"`
	Suggest       []ProjectSuggestion `json:"suggestions"`
	GitURL        string              `json:"git_url"`
	GitBranch     string              `json:"git_branch"`
	GitBase       string              `json:"git_base"`
	GitUser       string              `json:"git_user"`
	GitToken      bool                `json:"git_token_set"`
	GitKey        bool                `json:"git_ssh_key_set"`
	GitPush       bool                `json:"git_push"`
	GitPR         bool                `json:"git_pr"`
	GitTasks      bool                `json:"git_tasks"`
	GitConnecting bool                `json:"git_connecting,omitempty"`    // a repository is being cloned into it now
	GitConnectErr string              `json:"git_connect_error,omitempty"` // why the last try to connect one failed
	FinishPulls   bool                `json:"finish_pulls"`
	LastPush      string              `json:"last_push"`
	LastPR        string              `json:"last_pr"`
	Pinned        bool                `json:"pinned"`
	PausedAt      time.Time           `json:"paused_at,omitzero"`
	PausedBy      string              `json:"paused_by,omitempty"` // the name of who paused it, "" for yourself
	Files         int                 `json:"files"`
	Tasks         int                 `json:"tasks"`
	Role          string              `json:"role,omitempty"`      // "owner", "edit" or "use"; the people it is shared with see their own role
	SharedBy      string              `json:"shared_by,omitempty"` // the owner's name, for a project shared with you
	SharedWith    int                 `json:"shared_with,omitempty"`
	Virtual       bool                `json:"virtual,omitempty"`        // the Inbox (projects_inbox.go)
	SkillsWait    int                 `json:"skills_waiting,omitempty"` // skills in the files that wait for the owner's approval (repo_skills.go)
	SkillsKey     string              `json:"skills_key,omitempty"`     // which ones, for "Not now"
	Threads       *threadCounts       `json:"threads,omitempty"`        // projects_counts.go
}

// projectViews are the user's real projects; projectList (projects_inbox.go) puts the Inbox in front for the API.
func (c *Controller) projectViews(uid string) []projectView {
	c.mu.Lock()
	ps := make([]*Project, 0, len(c.projects))
	for _, p := range c.projects {
		if owns(uid, p.Owner) {
			ps = append(ps, p)
		}
	}
	counts := map[string]int{}
	for _, t := range c.tasks {
		if t.ProjectID != "" && owns(uid, t.Owner) { // your own tasks: other people's in a shared project are theirs
			counts[t.ProjectID]++
		}
	}
	all := make([]*Project, 0, len(c.projects))
	for _, p := range c.projects {
		all = append(all, p)
	}
	c.mu.Unlock()
	for _, p := range all { // projects shared with this person
		if !owns(uid, p.Owner) && c.projectAccess(uid, p) != "" {
			ps = append(ps, p)
		}
	}
	out := make([]projectView, 0, len(ps))
	for _, p := range ps {
		role := c.projectAccess(uid, p)
		sharedBy := ""
		if role != "owner" {
			sharedBy = "admin"
			if u := c.currentUser(p.Owner); u != nil {
				sharedBy = u.Name
			}
		}
		p.mu.Lock()
		out = append(out, projectView{ID: p.ID, Name: p.Name, Created: p.Created, Planner: p.Planner, ClaudeModel: p.ClaudeModel, MonthlyCapUSD: p.MonthlyCapUSD, Review: p.Review,
			SetupCommand: p.SetupCommand, TestCommand: p.TestCommand, FormatCommand: p.FormatCommand, AgentCommands: p.AgentCommands, FixRounds: p.FixRounds, TestMinutes: p.TestMinutes, CIFixLimit: p.CIFixLimit, NodeLabel: p.NodeLabel, Instr: p.Instructions, Suggest: append([]ProjectSuggestion(nil), p.Suggestions...), GitURL: p.GitURL, GitBranch: p.GitBranch, GitBase: p.GitBase, GitUser: p.GitUser,
			GitToken: p.GitTokenEnc != "", GitKey: p.GitKeyEnc != "", GitPush: p.GitPush, GitPR: p.GitPR, GitTasks: p.GitTasks, FinishPulls: p.finishOnLocked(),
			LastPush: p.LastPush, LastPR: p.LastPR, Pinned: p.Pinned, GitConnecting: p.connecting, GitConnectErr: p.connectErr, PausedAt: p.PausedAt, PausedBy: p.PausedBy, Tasks: counts[p.ID], Role: role, SharedWith: len(p.Members)})
		if role != "owner" { // the owner's git credentials and settings are not the member's to see
			v := &out[len(out)-1]
			v.GitToken, v.GitKey, v.GitUser, v.GitPush, v.GitPR, v.SharedWith = false, false, "", false, false, 0
			v.GitConnectErr = ""
			v.MonthlyCapUSD = 0
			v.SharedBy = sharedBy
		}
		p.mu.Unlock()
		if v := &out[len(out)-1]; v.PausedBy != "" {
			switch u := c.currentUser(v.PausedBy); {
			case ownerID(v.PausedBy) == ownerID(uid):
				v.PausedBy = ""
			case u != nil:
				v.PausedBy = u.Name
			default:
				v.PausedBy = "someone else"
			}
		}
		out[len(out)-1].Files = countRepoFiles(p.repoDir()) // repocount.go
		if role == "owner" {
			out[len(out)-1].SkillsWait, out[len(out)-1].SkillsKey = repoSkillsWaiting(p.dir, p.repoDir())
			out[len(out)-1].MonthSpentUSD = c.spendLedger().projectTotal(p.ID, time.Now())
		}
	}
	c.countThreads(uid, ps, out) // before the sort: out is still in the order of ps
	// By ID where names are equal: an order that changes by chance would send the whole list to every open page each second.
	slices.SortFunc(out, func(a, b projectView) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	return out
}

func (c *Controller) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects", c.auth(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, c.projectList(c.me(r).ID)) }))
	mux.HandleFunc("POST /api/projects", c.auth(c.handleCreateProject))
	mux.HandleFunc("POST /api/projects/{id}", c.auth(c.handleUpdateProject))
	mux.HandleFunc("POST /api/projects/{id}/pause", c.auth(c.handlePauseProject))
	mux.HandleFunc("POST /api/projects/{id}/resume", c.auth(c.handleResumeProject))
	mux.HandleFunc("DELETE /api/projects/{id}", c.auth(c.handleDeleteProject))
	mux.HandleFunc("POST /api/projects/{id}/git", c.auth(c.handleConnectGit))
	mux.HandleFunc("POST /api/projects/{id}/stash", c.auth(c.handleProjectStash))
	mux.HandleFunc("POST /api/projects/{id}/draft-instructions", c.auth(c.handleDraftInstructions))
	mux.HandleFunc("GET /api/projects/{id}/repo-skills", c.auth(c.handleRepoSkills))
	mux.HandleFunc("POST /api/projects/{id}/repo-skills", c.auth(c.handleApproveRepoSkills))
	mux.HandleFunc("GET /api/projects/{id}/always", c.auth(c.handleAlways))
	mux.HandleFunc("DELETE /api/projects/{id}/always/{grant}", c.auth(c.handleAlways))
	mux.HandleFunc("POST /api/projects/{id}/finish", c.auth(c.handleProjectFinish))
	mux.HandleFunc("GET /api/projects/{id}/ci-server", c.auth(c.handleCIServer))
	mux.HandleFunc("POST /api/projects/{id}/ci-server", c.auth(c.handleCIServer))
	mux.HandleFunc("POST /api/projects/{id}/pr-review", c.auth(c.handlePRReview))
	mux.HandleFunc("POST /api/projects/{id}/pr-review/post", c.auth(c.handlePRReviewPost))
	mux.HandleFunc("POST /api/projects/{id}/duplicate", c.auth(c.handleDuplicateProject))
	mux.HandleFunc("POST /api/projects/{id}/suggestions/{sid}/{act}", c.auth(c.handleProjectSuggestion))
	mux.HandleFunc("GET /api/projects/{id}/download", c.auth(c.handleDownloadProject))
	mux.HandleFunc("GET /api/projects/{id}/overview", c.auth(c.handleProjectOverview))
	mux.HandleFunc("GET /api/projects/{id}/suggested-commands", c.auth(c.handleSuggestCommands))
	mux.HandleFunc("POST /api/tasks/{id}/project", c.auth(c.handleTaskStartProject))
}

type projectReq struct {
	Name          string   `json:"name"`
	Planner       *string  `json:"planner"`
	ClaudeModel   *string  `json:"claude_model"` // "" follows Settings
	MonthlyCapUSD *float64 `json:"monthly_cap_usd"`
	Review        *bool    `json:"review"`
	SetupCommand  *string  `json:"setup_command"`
	TestCommand   *string  `json:"test_command"`
	FormatCommand *string  `json:"format_command"`
	AgentCommands *string  `json:"agent_commands"`
	FixRounds     *int     `json:"fix_rounds"`
	TestMinutes   *int     `json:"test_minutes"`
	CIFixLimit    *int     `json:"ci_fix_limit"`
	NodeLabel     *string  `json:"node_label"`
	Instr         *string  `json:"instructions"`
	WasInstr      *string  `json:"was_instructions"` // the text the person started from (writeTextChanged)
	GitURL        string   `json:"git_url"`
	GitBranch     *string  `json:"git_branch"`
	GitBase       *string  `json:"git_base"` // "" is the remote's default branch
	GitUser       *string  `json:"git_user"`
	GitToken      *string  `json:"git_token"`   // "" keeps the stored one; "-" removes it
	GitSSHKey     *string  `json:"git_ssh_key"` // same
	GitPush       *bool    `json:"git_push"`
	GitPR         *bool    `json:"git_pr"`
	GitTasks      *bool    `json:"git_tasks"` // a branch for each task
	Pinned        *bool    `json:"pinned"`

	byOwner bool // ownerByHand, set by the handler
}

// apply copies the request onto p (the git URL is only set at creation). Secrets are encrypted.
func (c *Controller) applyProjectReq(p *Project, req projectReq) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if req.MonthlyCapUSD != nil && *req.MonthlyCapUSD < 0 {
		return errors.New("monthly spending cap cannot be negative")
	}
	if n := strings.TrimSpace(req.Name); n != "" {
		p.Name = n
	}
	if req.Planner != nil {
		p.Planner = strings.TrimSpace(*req.Planner)
	}
	if req.ClaudeModel != nil {
		p.ClaudeModel = strings.TrimSpace(*req.ClaudeModel)
	}
	if req.MonthlyCapUSD != nil {
		p.MonthlyCapUSD = *req.MonthlyCapUSD
	}
	if req.Review != nil {
		v := *req.Review
		p.Review = &v
	}
	if req.SetupCommand != nil {
		p.SetupCommand = strings.TrimSpace(*req.SetupCommand)
	}
	if req.TestCommand != nil {
		p.TestCommand = strings.TrimSpace(*req.TestCommand)
	}
	if req.FormatCommand != nil {
		p.FormatCommand = strings.TrimSpace(*req.FormatCommand)
	}
	if req.AgentCommands != nil {
		p.AgentCommands = normAgentCommands(*req.AgentCommands)
	}
	if req.FixRounds != nil {
		p.FixRounds = clampFixRounds(*req.FixRounds)
	}
	if req.CIFixLimit != nil {
		p.CIFixLimit = clampCIFixes(*req.CIFixLimit)
	}
	if req.TestMinutes != nil {
		p.TestMinutes = clampTestMinutes(*req.TestMinutes)
	}
	if req.NodeLabel != nil {
		p.NodeLabel = normLabel(*req.NodeLabel)
	}
	if req.Instr != nil {
		was := p.Instructions
		p.Instructions = clipInstructions(*req.Instr)
		if req.byOwner || p.Instructions != was { // in one step with the text; sent again by the owner as it is, it is theirs too
			p.instrWrittenLocked(req.byOwner, true)
		}
	}
	if req.GitBranch != nil {
		p.GitBranch = strings.TrimSpace(*req.GitBranch)
	}
	if req.GitBase != nil {
		p.GitBase = strings.TrimSpace(*req.GitBase)
	}
	if req.GitUser != nil {
		p.GitUser = strings.TrimSpace(*req.GitUser)
	}
	if req.GitPush != nil {
		p.GitPush = *req.GitPush
	}
	if req.GitPR != nil {
		p.GitPR = *req.GitPR
	}
	if req.GitTasks != nil {
		p.GitTasks = *req.GitTasks
	}
	if req.Pinned != nil {
		p.Pinned = *req.Pinned
	}
	for _, s := range []struct {
		in  *string
		out *string
	}{{req.GitToken, &p.GitTokenEnc}, {req.GitSSHKey, &p.GitKeyEnc}} {
		switch {
		case s.in == nil || *s.in == "":
		case *s.in == "-":
			*s.out = ""
		default:
			enc, err := c.encrypt(strings.TrimSpace(*s.in) + "\n")
			if err != nil {
				return err
			}
			*s.out = enc
		}
	}
	return nil
}

// instrWrittenLocked notes who changed the instructions: the owner at the web UI, or anyone else. whole: they saved the
// whole text, so what others had written stands there by the owner's choice; adding a line says nothing about the rest.
// p.mu is held.
func (p *Project) instrWrittenLocked(byOwner, whole bool) {
	if !byOwner {
		p.InstrOthers = p.Instructions != ""
	} else if whole {
		p.InstrOthers = false
	}
}

// ownerByHand reports whether a request is the project's owner at the web UI.
func (c *Controller) ownerByHand(r *http.Request, p *Project) bool {
	return owns(c.me(r).ID, p.Owner) && c.byHand(r)
}

func (c *Controller) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var req projectReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		writeJSON(w, 400, map[string]string{"error": "give the project a name"})
		return
	}
	p := &Project{Schema: projectSchema, Owner: c.me(r).ID, ID: newID("proj"), Created: time.Now(), slot: make(chan struct{}, 1)}
	p.dir = filepath.Join(c.projectsDir(), p.ID)
	p.GitURL = strings.TrimSpace(req.GitURL)
	if req.Planner != nil {
		if err := c.knownPlanner(strings.TrimSpace(*req.Planner)); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := c.checkProjectModel(req.ClaudeModel, ""); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	req.byOwner = c.ownerByHand(r, p)
	if err := c.applyProjectReq(p, req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	fail := func(code int, err error) {
		os.RemoveAll(p.dir)
		writeJSON(w, code, map[string]string{"error": err.Error()})
	}
	if err := checkGitTasks(p.GitTasks, p.GitPush, p.GitURL); err != nil {
		fail(400, err)
		return
	}
	if p.GitURL == "" {
		if p.GitPush || p.GitPR {
			fail(400, errors.New("pushing needs a git URL"))
			return
		}
		if err := os.MkdirAll(p.repoDir(), 0o755); err != nil {
			fail(500, err)
			return
		}
	} else {
		if p.GitPR {
			if err := checkPulls(r.Context(), p.GitURL, p.GitTokenEnc != ""); err != nil {
				fail(400, err)
				return
			}
		}
		if err := c.cloneProject(r.Context(), p); err != nil {
			fail(400, err)
			return
		}
	}
	if err := p.save(); err != nil {
		fail(500, err)
		return
	}
	c.mu.Lock()
	c.projects[p.ID] = p
	c.mu.Unlock()
	writeJSON(w, 200, map[string]string{"id": p.ID})
}

func (c *Controller) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	if refuseInbox(w, r.PathValue("id"), "renamed or given settings") {
		return
	}
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	var req projectReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	// The base branch is looked up on the remote first, which can take a while: before any lock, and before anything is applied.
	p.mu.Lock()
	wasBase, hasGit := p.GitBase, p.GitURL != ""
	p.mu.Unlock()
	if req.GitBase != nil && c.projectAccess(c.me(r).ID, p) == "owner" {
		base := strings.TrimSpace(*req.GitBase)
		switch {
		case !hasGit:
			req.GitBase = nil // a plain folder has none
		case base == wasBase:
			req.GitBase = nil
		default:
			found, err := c.findBase(r.Context(), p, base)
			if err != nil {
				writeJSON(w, 400, map[string]string{"error": err.Error()})
				return
			}
			req.GitBase = &found
		}
	}
	c.textMu.Lock() // two people saving at once: the second one is compared with what the first one saved
	defer c.textMu.Unlock()
	p.mu.Lock()
	oldInstr, oldPlanner, oldName, oldAgent := p.Instructions, p.Planner, p.Name, p.AgentCommands
	oldTest, oldFormat, oldModel, oldSetup := p.TestCommand, p.FormatCommand, p.ClaudeModel, p.SetupCommand
	oldCap := p.MonthlyCapUSD
	p.mu.Unlock()
	if c.projectAccess(c.me(r).ID, p) != "owner" { // people it is shared with may change the settings, not the name, git, pin or the commands every task runs on the owner's nodes
		if (strings.TrimSpace(req.Name) != "" && strings.TrimSpace(req.Name) != oldName) || req.GitURL != "" || req.GitBranch != nil || req.GitBase != nil || req.GitUser != nil ||
			req.GitToken != nil || req.GitSSHKey != nil || req.GitPush != nil || req.GitPR != nil || req.GitTasks != nil || req.Pinned != nil ||
			(req.AgentCommands != nil && normAgentCommands(*req.AgentCommands) != oldAgent) ||
			(req.SetupCommand != nil && strings.TrimSpace(*req.SetupCommand) != oldSetup) ||
			(req.TestCommand != nil && strings.TrimSpace(*req.TestCommand) != oldTest) ||
			(req.FormatCommand != nil && strings.TrimSpace(*req.FormatCommand) != oldFormat) ||
			// The planner and its model decide whose money the owner's next tasks and chats spend, and how much.
			(req.Planner != nil && strings.TrimSpace(*req.Planner) != oldPlanner) ||
			(req.MonthlyCapUSD != nil && *req.MonthlyCapUSD != oldCap) ||
			(req.ClaudeModel != nil && strings.TrimSpace(*req.ClaudeModel) != oldModel) {
			writeJSON(w, 403, map[string]string{"error": "only the project's owner can rename it, pin it, or change its git settings, planner, Claude model, spending cap, setup command, test command, format check or Agent commands"})
			return
		}
	}
	if req.Instr != nil && req.WasInstr != nil && *req.WasInstr != oldInstr && strings.TrimSpace(*req.Instr) != oldInstr {
		writeTextChanged(w, "the project's instructions", oldInstr)
		return
	}
	if req.Planner != nil && strings.TrimSpace(*req.Planner) != oldPlanner {
		if err := c.knownPlanner(strings.TrimSpace(*req.Planner)); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if err := c.checkProjectModel(req.ClaudeModel, oldModel); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	// Checked before anything is applied: a refused request must leave the
	// project as it was (it used to keep the bad branch in memory, and the next
	// save wrote it to project.json).
	p.mu.Lock()
	branch, push, pr, gitURL, tasks := p.GitBranch, p.GitPush, p.GitPR, p.GitURL, p.GitTasks
	tasksWas, prWas, hasToken := tasks, pr, p.GitTokenEnc != ""
	p.mu.Unlock()
	if req.GitBranch != nil {
		if b := strings.TrimSpace(*req.GitBranch); b != "" || gitURL == "" {
			branch = b
		} else {
			req.GitBranch = nil // an empty name on a git project keeps the branch it has: pushes need one
		}
	}
	if req.GitPush != nil {
		push = *req.GitPush
	}
	if req.GitPR != nil {
		pr = *req.GitPR
	}
	if req.GitTasks != nil {
		tasks = *req.GitTasks
	}
	if err := checkGitTasks(tasks, push, gitURL); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if ((push || pr) && gitURL == "") || (branch != "" && gitURL != "" && !validBranch(branch)) {
		writeJSON(w, 400, map[string]string{"error": "check the git branch name; pushing needs a git URL"})
		return
	}
	if req.GitToken != nil && *req.GitToken != "" {
		hasToken = *req.GitToken != "-"
	}
	if pr && !prWas {
		if err := checkPulls(r.Context(), gitURL, hasToken); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	req.byOwner = c.ownerByHand(r, p)
	if err := c.applyProjectReq(p, req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	p.mu.Lock()
	instrChanged, plannerChanged, newPlanner := p.Instructions != oldInstr, p.Planner != oldPlanner, p.Planner
	p.mu.Unlock()
	if err := p.save(); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if req.MonthlyCapUSD != nil && *req.MonthlyCapUSD != oldCap {
		c.wakeCapPaused("project", p.ID)
	}
	refreshCopy(filepath.Join(p.dir, "project.json")) // instructions or a git token that were just removed must not stay readable in the previous copy
	if instrChanged {
		c.projectEvent(p, "instructions", "Updated project instructions")
	}
	if plannerChanged {
		p.mu.Lock()
		claudeModel := p.ClaudeModel
		p.mu.Unlock()
		c.projectEvent(p, "planner", plannerNoteStart+c.plannerName(newPlanner, claudeModel, true))
	}
	note := ""
	if req.GitBase != nil && *req.GitBase != wasBase {
		note = "Pull requests now go to " + *req.GitBase + ". The working branch stays as it is, because it has work of its own or a task is using it."
		if tasks {
			note = "New tasks now start from " + *req.GitBase + ", and their pull requests go to it."
		} else if c.moveToBase(r.Context(), p, wasBase, *req.GitBase) {
			note = "New work now starts from " + *req.GitBase + ", and pull requests go to it."
		}
		c.projectEvent(p, "git", "Base branch changed to "+*req.GitBase)
	}
	if tasks && !tasksWas {
		c.projectEvent(p, "git", "Each new task now gets a branch of its own")
		why := c.ownWork(r.Context(), p)
		if why != "" {
			note = strings.TrimSpace(note + " The project's own files have " + why + ". They stay as they are, and new tasks do not have that work.")
		}
	}
	p.mu.Lock()
	base := p.GitBase
	p.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true, "note": note, "git_base": base})
}

// moveAll renames each folder that exists to its new place; when one fails, those already moved go back.
func moveAll(moves [][2]string) error {
	for i, m := range moves {
		var err error
		if st, there := os.Lstat(m[1]); there == nil && !st.IsDir() {
			err = &os.PathError{Op: "move", Path: m[1], Err: os.ErrExist} // Windows would put the folder in the file's place
		} else {
			err = os.Rename(m[0], m[1])
		}
		if err == nil || errors.Is(err, os.ErrNotExist) {
			continue
		}
		for _, back := range slices.Backward(moves[:i]) {
			if e := os.Rename(back[1], back[0]); e != nil && !errors.Is(e, os.ErrNotExist) {
				log.Printf("project delete: could not move %s back: %v", back[1], e)
			}
		}
		return err
	}
	return nil
}

// handleDeleteProject removes a project together with its tasks. A task that is
// still working blocks it (stop it first). ?artifacts=archive moves the owner's
// uploads and the tasks' outputs into <data>/archive/projects/ and keeps the
// project's Stash as an ordinary Stash; ?artifacts=delete (the default) removes
// them. The project's files (repo/) go either way; a git remote is not touched.
func (c *Controller) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	if refuseInbox(w, r.PathValue("id"), "deleted") {
		return
	}
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	archive := r.URL.Query().Get("artifacts") == "archive"
	c.mu.Lock()
	var tasks []*Task
	for _, t := range c.tasks {
		if t.ProjectID == p.ID {
			tasks = append(tasks, t)
		}
	}
	c.mu.Unlock()
	for _, t := range tasks {
		if taskActive(t) {
			writeJSON(w, 409, map[string]string{"error": "a task in this project is still working; stop it first, then delete the project"})
			return
		}
	}
	var arch string
	if archive {
		arch = filepath.Join(c.dataDir, "archive", "projects", archiveName(p.Name, p.ID))
		if err := os.MkdirAll(arch, 0o700); err != nil {
			writeJSON(w, 500, map[string]string{"error": "could not make the archive folder: " + err.Error()})
			return
		}
		// All files are moved before anything is deleted, and moved back when one cannot be: a failed move loses nothing.
		moves := [][2]string{{p.artifactsDir(), filepath.Join(arch, "uploads")}}
		for _, t := range tasks {
			t.waitStopped() // a stopped task may still be putting its files in place
			moves = append(moves, [2]string{t.artifactsDir(), filepath.Join(arch, "task-"+t.ID)})
		}
		if err := moveAll(moves); err != nil {
			writeJSON(w, 500, map[string]string{"error": "could not archive the files, so the project was not deleted: " + err.Error()})
			return
		}
	}
	c.deleteProjectNow(p, tasks, archive)
	writeJSON(w, 200, map[string]any{"ok": true, "tasks": len(tasks), "archive": arch != ""})
}

// deleteProjectNow removes a project whose tasks have stopped: the tasks, the conversations of everyone in it, its
// files and, unless they were archived, its searchable files. Deleting an account (user_delete.go) ends here too.
func (c *Controller) deleteProjectNow(p *Project, tasks []*Task, archive bool) {
	for _, t := range tasks {
		c.removeTask(t)
	}
	c.mu.Lock()
	delete(c.projects, p.ID)
	c.mu.Unlock()
	p.mu.Lock()
	stashID := p.StashID
	p.mu.Unlock()
	if stashID != "" {
		if archive {
			c.stashDetach(stashID, p.Name)
		} else {
			c.stashDelete(stashID)
		}
	}
	pc := p.chatLog()
	pc.mu.Lock()
	if pc.cancel != nil {
		pc.cancel()
	}
	pc.mu.Unlock()
	projectChats.Delete(pc.path)
	c.removeProjectChats(p.ID)
	removeForGood(p.dir)
	c.forgetJobs(p.ID)                                                    // before the spending: a cost that arrives late then brings no name back
	c.spendDeleted("projchat_"+p.ID, "projdraft_"+p.ID, "prreview_"+p.ID) // each has the project's name in its title
}

// archiveName is a safe folder name for an archived project.
func archiveName(name, id string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	n := strings.Trim(b.String(), "-")
	if len(n) > 40 {
		n = n[:40]
	}
	if n == "" {
		return id
	}
	return n + "-" + id
}

// handleDuplicateProject makes a new project with a copy of p's files (with
// their git history), settings and instructions. Tasks, the conversation and
// suggested rules are not copied, the copy is not pinned, and pushing and pull
// requests start off so the copy never pushes to the original's branch by
// surprise. {"detach": true} disconnects the copy from the git repository:
// its files are copied without .git and the git settings are left out. A task working in p holds its slot, and the copy waits for none:
// it is refused, so it never catches files half written.
func (c *Controller) handleDuplicateProject(w http.ResponseWriter, r *http.Request) {
	if refuseInbox(w, r.PathValue("id"), "duplicated") {
		return
	}
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	var req struct {
		Detach bool `json:"detach"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, 400, map[string]string{"error": msgBadRequest})
			return
		}
	}
	select {
	case p.slot <- struct{}{}:
		defer func() { <-p.slot }()
	default:
		writeJSON(w, 409, map[string]string{"error": "a task is working in this project; duplicate it when the task finishes"})
		return
	}
	p.mu.Lock()
	cp := &Project{Schema: projectSchema, Owner: c.me(r).ID, ID: newID("proj"), Created: time.Now(), slot: make(chan struct{}, 1),
		Name: copyName(p.Name), Planner: p.Planner, ClaudeModel: p.ClaudeModel, MonthlyCapUSD: p.MonthlyCapUSD, SetupCommand: p.SetupCommand, TestCommand: p.TestCommand, FormatCommand: p.FormatCommand, AgentCommands: p.AgentCommands, FixRounds: p.FixRounds,
		TestMinutes: p.TestMinutes, CIFixLimit: p.CIFixLimit, NodeLabel: p.NodeLabel, Instructions: p.Instructions, InstrOthers: p.InstrOthers,
		GitURL: p.GitURL, GitBranch: p.GitBranch, GitBase: p.GitBase, GitParked: p.GitParked, GitUser: p.GitUser, GitTokenEnc: p.GitTokenEnc, GitKeyEnc: p.GitKeyEnc}
	if p.Review != nil {
		v := *p.Review
		cp.Review = &v
	}
	if req.Detach {
		cp.GitURL, cp.GitBranch, cp.GitBase, cp.GitParked, cp.GitUser, cp.GitTokenEnc, cp.GitKeyEnc = "", "", "", "", "", "", ""
	}
	src := p.repoDir()
	p.mu.Unlock()
	cp.dir = filepath.Join(c.projectsDir(), cp.ID)
	fail := func(err error) {
		os.RemoveAll(cp.dir)
		writeJSON(w, 500, map[string]string{"error": err.Error()})
	}
	if err := os.MkdirAll(cp.repoDir(), 0o755); err != nil {
		fail(err)
		return
	}
	p.gitMu.Lock() // no task's commit or fetch goes on while .git is copied
	err := copyProjectFiles(src, cp.repoDir())
	p.gitMu.Unlock()
	if err != nil {
		fail(err)
		return
	}
	if err := os.RemoveAll(filepath.Join(cp.repoDir(), ".git", "worktrees")); err != nil { // the tasks' copies are not the duplicate's
		fail(err)
		return
	}
	if req.Detach {
		if err := os.RemoveAll(filepath.Join(cp.repoDir(), ".git")); err != nil {
			fail(err)
			return
		}
	}
	if err := cp.save(); err != nil {
		fail(err)
		return
	}
	c.mu.Lock()
	c.projects[cp.ID] = cp
	c.mu.Unlock()
	writeJSON(w, 200, map[string]string{"id": cp.ID, "name": cp.Name})
}

// copyName gives a duplicate's name: "Dice" -> "Dice (copy)", "Dice (copy)" -> "Dice (copy 2)".
func copyName(name string) string {
	if base, ok := strings.CutSuffix(name, " (copy)"); ok {
		return base + " (copy 2)"
	}
	if i := strings.LastIndex(name, " (copy "); i > 0 && strings.HasSuffix(name, ")") {
		if n, err := strconv.Atoi(name[i+7 : len(name)-1]); err == nil && n > 1 {
			return name[:i] + " (copy " + strconv.Itoa(n+1) + ")"
		}
	}
	return name + " (copy)"
}

func (c *Controller) handleDownloadProject(w http.ResponseWriter, r *http.Request) {
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	// A file of this request's own: two downloads at once used to share download.zip and damage each other.
	f, err := createTemp(p.dir, "download-*.zip")
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	zp := f.Name()
	f.Close()
	defer os.Remove(zp)
	if err := zipDir(p.repoDir(), zp); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	name := titleFileName(p.Name)
	if name == "" {
		name = p.ID
	}
	setDownload(w, name+".zip")
	http.ServeFile(w, r, zp)
}
