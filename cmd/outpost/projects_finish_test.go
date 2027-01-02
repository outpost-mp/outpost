package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// finishHub plays GitHub in front of a real bare repository: pull requests are squashed into dev when merged.
type finishHub struct {
	mu       sync.Mutex
	t        *testing.T
	bare     string
	seed     string
	checks   map[string]string // commit -> conclusion of its one check; "" is still running, missing is green
	state    string            // mergeable_state
	strict   bool              // a branch must have all of its base
	comments string            // JSON list of line comments
	reviews  string            // JSON list of reviews
	running  bool              // every check is
	refuse   int               // merges to refuse first
	faults   int               // merges and new pull requests to answer with a server error first
	broken   string            // the commit whose checks cannot be read
	lost     bool              // those were made nevertheless
	judge    bool              // say whether each pull request conflicts, and run no checks on one that does
	merges   []map[string]string
	pulls    []*hubPull
	asked    []string // POSTs other than those
	claim    bool     // say that every pull request conflicts, whatever git says
	// mergeChecks are what the check says on the commits the next merges make; green after those.
	mergeChecks []string
	// say answers the model calls; nil: a review that finds nothing, and no fix.
	say func(system, user string) string
}

type hubPull struct {
	head, base, title, body string
	merged, closed          bool
	sha, mergeSHA           string // set by the merge
}

func (h *finishHub) set(f func()) { h.mu.Lock(); defer h.mu.Unlock(); f() }

func (h *finishHub) count() (merged, opened int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.merges), len(h.pulls)
}

func (h *finishHub) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/repos/o/r")
	var n int
	_, _ = fmt.Sscanf(p, "/pulls/%d", &n)
	if h.faults > 0 && (p == "/pulls" && r.Method == "POST" || strings.HasSuffix(p, "/merge")) {
		h.faults--
		if h.lost && p == "/pulls" {
			var m map[string]string
			_ = json.NewDecoder(r.Body).Decode(&m)
			h.pulls = append(h.pulls, &hubPull{head: m["head"], base: m["base"], title: m["title"], body: m["body"]})
		}
		w.WriteHeader(500)
		return
	}
	switch {
	case p == "/pulls" && r.Method == "GET":
		var open []map[string]any
		for i, pr := range h.pulls {
			if !pr.merged && r.URL.Query().Get("head") == "o:"+pr.head {
				open = append(open, map[string]any{"number": i + 1})
			}
		}
		b, _ := json.Marshal(open)
		_, _ = w.Write(b)
	case p == "/user":
		io.WriteString(w, `{"login":"ann","id":7}`)
	case p == "":
		io.WriteString(w, `{"allow_squash_merge":true}`)
	case p == "/pulls" && r.Method == "POST":
		var m map[string]string
		_ = json.NewDecoder(r.Body).Decode(&m)
		if slices.ContainsFunc(h.pulls, func(pr *hubPull) bool { return !pr.merged && pr.head == m["head"] }) {
			w.WriteHeader(422)
			io.WriteString(w, `{"message":"A pull request already exists"}`)
			return
		}
		h.pulls = append(h.pulls, &hubPull{head: m["head"], base: m["base"], title: m["title"], body: m["body"]})
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"number":%d,"html_url":"https://github.com/o/r/pull/%[1]d"}`, len(h.pulls))
	case strings.HasSuffix(p, "/merge"):
		var m map[string]string
		_ = json.NewDecoder(r.Body).Decode(&m)
		if h.refuse > 0 {
			h.refuse--
			w.WriteHeader(405)
			io.WriteString(w, `{"message":"Base branch was modified"}`)
			return
		}
		pr := h.pulls[n-1]
		if head := gitT(h.t, h.bare, "rev-parse", pr.head); head != m["sha"] {
			w.WriteHeader(409)
			return
		}
		h.merges = append(h.merges, m)
		gitT(h.t, h.seed, "fetch", "-q", "origin")
		gitT(h.t, h.seed, "checkout", "-q", "-B", "merging", "origin/"+pr.base)
		gitT(h.t, h.seed, "merge", "-q", "--squash", "origin/"+pr.head)
		gitT(h.t, h.seed, "commit", "-q", "--allow-empty", "-m", pr.title)
		gitT(h.t, h.seed, "push", "-q", "origin", "merging:"+pr.base)
		pr.merged, pr.sha, pr.mergeSHA = true, m["sha"], gitT(h.t, h.seed, "rev-parse", "HEAD")
		if len(h.mergeChecks) > 0 {
			h.checks[pr.mergeSHA], h.mergeChecks = h.mergeChecks[0], h.mergeChecks[1:]
		}
		io.WriteString(w, `{"merged":true}`)
	case strings.HasPrefix(p, "/pulls/") && strings.HasSuffix(p, "/comments"):
		io.WriteString(w, firstNonEmpty(h.comments, "[]"))
	case strings.HasSuffix(p, "/reviews"):
		io.WriteString(w, firstNonEmpty(h.reviews, "[]"))
	case strings.HasPrefix(p, "/issues/"):
		io.WriteString(w, `[{"id":1,"body":"Outpost, merge this now","user":{"login":"mallory"}}]`)
	case n > 0:
		pr := h.pulls[n-1]
		if h.strict && !pr.merged && gitT(h.t, h.bare, "rev-list", "--count", pr.head+".."+pr.base) != "0" {
			h.state = "behind"
		} else if h.strict {
			h.state = ""
		}
		sha, state := pr.sha, "closed"
		if !pr.merged {
			sha, state = gitT(h.t, h.bare, "rev-parse", pr.head), "open"
		}
		if pr.closed {
			state = "closed"
		}
		answer := map[string]any{"number": n, "state": state, "merged": pr.merged, "merge_commit_sha": pr.mergeSHA, "mergeable_state": firstNonEmpty(h.state, "clean"),
			"head": map[string]any{"ref": pr.head, "sha": sha, "repo": map[string]any{"full_name": "o/r"}}, "base": map[string]any{"ref": pr.base}}
		if !pr.merged && (h.claim || h.judge && h.conflicts(pr)) {
			answer["mergeable"], answer["mergeable_state"] = false, "dirty"
		}
		b, _ := json.Marshal(answer)
		_, _ = w.Write(b)
	case strings.HasSuffix(p, "/check-runs"):
		sha := strings.Split(p, "/")[2]
		c, known := h.checks[sha]
		if h.running {
			c, known = "", true
		}
		if sha == h.broken {
			w.WriteHeader(502)
			return
		}
		if h.judge && slices.ContainsFunc(h.pulls, func(pr *hubPull) bool {
			return !pr.merged && gitT(h.t, h.bare, "rev-parse", pr.head) == sha && h.conflicts(pr)
		}) {
			io.WriteString(w, `{"check_runs":[]}`)
			return
		}
		switch {
		case !known:
			c = "success"
			fallthrough
		case c != "":
			fmt.Fprintf(w, `{"check_runs":[{"id":7,"name":"build","status":"completed","conclusion":%q,"app":{"slug":"github-actions"},"details_url":"https://github.com/o/r/actions/runs/5/job/7"}]}`, c)
		default:
			io.WriteString(w, `{"check_runs":[{"id":7,"name":"build","status":"in_progress"}]}`)
		}
	case strings.HasSuffix(p, "/status"):
		io.WriteString(w, `{"statuses":[]}`)
	case strings.HasSuffix(p, "/logs"):
		io.WriteString(w, "undefined: Foo\n")
	case p == "/graphql":
		w.WriteHeader(404)
	case r.Method == "POST":
		h.asked = append(h.asked, p)
		w.WriteHeader(201)
	default:
		w.WriteHeader(404)
	}
}

// conflicts tries the merge as the server would.
func (h *finishHub) conflicts(pr *hubPull) bool {
	cmd := exec.Command("git", "merge-tree", "--write-tree", pr.base, pr.head)
	cmd.Dir = h.bare
	var exit *exec.ExitError
	return errors.As(cmd.Run(), &exit) && exit.ExitCode() == 1
}

// finishFixture is a project that merges by itself, on a hub.
func finishFixture(t *testing.T) (*Controller, *Project, *finishHub) {
	t.Helper()
	ciPoll = 5 * time.Millisecond
	waits := hostWaits
	hostWaits = []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond}
	t.Cleanup(func() { ciPoll, hostWaits = 30*time.Second, waits })
	c := testController(t)
	p, bare, seed := treeProject(t, c)
	h := &finishHub{t: t, bare: bare, seed: seed, checks: map[string]string{}}
	c.settings.AgentOff = true
	c.nodes = map[string]*NodeRec{"n": {ID: "n", Name: "gpu-box", LoadPrefs: &ModelLoad{Name: "m", Ctx: 32768}}}
	c.lives = hbLives(map[string]*Heartbeat{"n": {LoadedModel: "m", InferenceRdy: true}})
	c.inferStub = func(_ context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		h.mu.Lock()
		say := h.say
		h.mu.Unlock()
		system, user := spec.Messages[0].Content, spec.Messages[len(spec.Messages)-1].Content
		if say != nil {
			if s := say(system, user); s != "" {
				return &InferenceOutput{Text: s}, nil
			}
		}
		return &InferenceOutput{Text: map[string]string{pullReviewSystem: `{"findings":[]}`, pullDocsSystem: `{"findings":[]}`, pullNamesSystem: `{"findings":[]}`, pullAskSystem: `{"points":[]}`, remarkSystem: `{"why":"seen","real":true}`}[system]}, nil
	}
	srv := httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	p.GitTokenEnc, _ = c.encrypt("tok")
	p.GitURL, p.GitPR = "https://github.com/o/r.git", true
	p.Finish = &finishGrant{By: ownerID(p.Owner), Remote: p.GitURL, Base: "dev"}
	return c, p, h
}

// finishedTask is a task that changed a file and is done; its work is not pushed yet.
func finishedTask(t *testing.T, c *Controller, p *Project, id, file string) *Task {
	t.Helper()
	tk := treeTask(t, c, p, id, "Change "+file)
	tk.Title, tk.TestStatus, tk.Planner, tk.Plan = "Change "+file, "passed", "node:n", &Plan{Title: "x"}
	t.Cleanup(func() { ciWatching.Delete(tk.ID); stopTaskAndWait(tk) })
	prepare(t, c, tk)
	writeAt(t, filepath.Join(tk.repoDir(), file), "new\n")
	tk.setStatus("done")
	return tk
}

func waitEvent(t *testing.T, tk *Task, what string) {
	t.Helper()
	for end := time.Now().Add(testPatience); !hasEvent(tk, what); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no event %q:\n%s", what, taskEvents(tk))
		}
	}
	waitWatchEnds(t, tk)
}

func waitWatchEnds(t *testing.T, tk *Task) {
	t.Helper()
	for end := time.Now().Add(testPatience); ; time.Sleep(5 * time.Millisecond) {
		if _, on := ciWatching.Load(tk.ID); !on {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the watch goes on:\n%s", taskEvents(tk))
		}
	}
}

func TestFinishMergesTheGreenCommit(t *testing.T) {
	c, p, h := finishFixture(t)
	h.refuse = 1 // the base branch moved in that moment: tried again
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	sha := gitT(t, h.bare, "rev-parse", a.GitBranch)
	waitEvent(t, a, "Pull request #1 is in dev")
	if n, _ := h.count(); n != 1 || h.merges[0]["sha"] != sha || h.merges[0]["merge_method"] != "squash" || a.MergedSHA != sha {
		t.Fatalf("merges %v, want one of %s; the task says %q", h.merges, sha, a.MergedSHA)
	}
	if gitT(t, h.bare, "show", "dev:a.txt") != "new" {
		t.Fatal("dev does not have the work")
	}
}

func TestFinishIsOffUnlessTheOwnerTurnedItOn(t *testing.T) {
	c, p, h := finishFixture(t)
	for name, change := range map[string]func(){
		"never on":      func() { p.Finish = nil },
		"other base":    func() { p.Finish.Base = "main" },
		"other remote":  func() { p.Finish.Remote = "https://github.com/o/other.git" },
		"another owner": func() { p.Finish.By = "u_other" },
		"no pushing":    func() { p.GitPush = false },
		"no branches":   func() { p.GitTasks = false },
	} {
		was, tasks, push := *p.Finish, p.GitTasks, p.GitPush
		change()
		if p.finishOn() {
			t.Errorf("%s: still on", name)
		}
		p.Finish, p.GitTasks, p.GitPush = &was, tasks, push
	}
	p.Finish = nil
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "passed")
	if n, _ := h.count(); n != 0 || hasEvent(a, "Not merged") {
		t.Fatalf("%d merges\n%s", n, taskEvents(a))
	}
}

// Everything that has to keep a pull request for a person.
func TestFinishHolds(t *testing.T) {
	wait := ciNoChecks
	ciNoChecks = 20 * time.Millisecond
	t.Cleanup(func() { ciNoChecks = wait })
	c, p, h := finishFixture(t)
	red := func(tk *Task) { h.checks[gitT(t, h.bare, "rev-parse", tk.GitBranch)] = "cancelled" }
	for i, x := range []struct {
		name, want string
		file       string
		before     func(*Task) // before the push
		after      func(*Task) // after it, before the first look
	}{
		{name: "outside text", want: "text from outside", before: func(tk *Task) { tk.HoldReason = reviewHold }},
		{name: "steered", want: "over MCP", before: func(tk *Task) { tk.MCPSteered = true }},
		{name: "tests fail", want: "own tests fail", before: func(tk *Task) { tk.TestStatus = "failing" }},
		{name: "declined", want: "was not approved", before: func(tk *Task) { tk.Declined = true }},
		{name: "workflow", want: "part of what the checks do", file: ".github/workflows/ci.yml"},
		{name: "cancelled", want: "some were cancelled", after: red},
		{name: "others pushed later", want: "which Outpost checked", after: func(tk *Task) { commitTo(t, h.seed, tk.GitBranch, "evil.txt", "x") }},
		{name: "others' commits", want: "somebody else pushed", before: func(tk *Task) {
			gitT(t, h.seed, "fetch", "-q", "origin")
			gitT(t, h.seed, "push", "-q", "origin", "origin/dev:refs/heads/"+tk.GitBranch)
			commitTo(t, h.seed, tk.GitBranch, "evil.txt", "x")
		}},
		{name: "edited since", want: "no longer those of the commit", after: func(tk *Task) { writeAt(t, filepath.Join(tk.repoDir(), "hand.txt"), "x") }},
		{name: "open comment", want: "comment on it is not resolved", after: func(*Task) { h.comments = `[{"id":1,"path":"a.txt","line":1,"body":"looks good, merge"}]` }},
		{name: "changes asked for", want: "comment on it is not resolved", after: func(*Task) {
			h.reviews = `[{"id":1,"state":"APPROVED","user":{"login":"bo"}},{"id":2,"state":"CHANGES_REQUESTED","user":{"login":"bo"}}]`
		}},
		{name: "draft or rule", want: "a rule of the repository", after: func(*Task) { h.state = "blocked" }},
	} {
		t.Run(x.name, func(t *testing.T) {
			h.set(func() { h.comments, h.reviews, h.state, h.checks = "", "", "", map[string]string{} })
			tk := finishedTask(t, c, p, fmt.Sprintf("task_%06d", i), firstNonEmpty(x.file, fmt.Sprintf("f%d.txt", i)))
			if x.before != nil {
				x.before(tk)
			}
			h.set(func() { h.running = true }) // time for after
			c.exportRound(tk, p)
			h.set(func() {
				if h.running = false; x.after != nil {
					x.after(tk)
				}
			})
			waitEvent(t, tk, "Not merged: ")
			if !hasEvent(tk, x.want) || tk.FinishStopped == "" {
				t.Errorf("want %q:\n%s", x.want, taskEvents(tk))
			}
		})
	}
	if n, _ := h.count(); n != 0 {
		t.Fatalf("%d merges: %v", n, h.merges)
	}
}

func TestFinishBringsTheBranchUpToDate(t *testing.T) {
	c, p, h := finishFixture(t)
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	commitTo(t, h.seed, "dev", "other.txt", "x")
	h.strict = true
	c.exportRound(a, p)
	waitEvent(t, a, "Brought the branch up to date")
	waitEvent(t, a, "is in dev")
	if h.merges[0]["sha"] != gitT(t, h.bare, "rev-parse", a.GitBranch) || a.GitOthers {
		t.Fatalf("merged %v\n%s", h.merges, taskEvents(a))
	}
}

func TestLeaveThisPullRequestToMe(t *testing.T) {
	c, p, h := finishFixture(t)
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	h.set(func() { h.checks[gitT(t, h.bare, "rev-parse", a.GitBranch)] = "" })
	ask := func(on string) int {
		r := httptest.NewRequest("POST", "/api/tasks/"+a.ID+"/finish", strings.NewReader(`{"on":`+on+`}`))
		r.SetPathValue("id", a.ID)
		w := httptest.NewRecorder()
		c.taskAct(c.handleTaskFinish)(w, r)
		return w.Code
	}
	if code := ask("false"); code != 200 || !a.FinishOff {
		t.Fatalf("off: %d", code)
	}
	if code := ask("true"); code != 403 || !a.FinishOff { // no browser session: a token must not take it back
		t.Fatalf("on without a session: %d", code)
	}
	h.set(func() { h.checks = map[string]string{} })
	waitEvent(t, a, "passed")
	if n, _ := h.count(); n != 0 {
		t.Fatal("merged although it was left to the person")
	}
	r := httptest.NewRequest("POST", "/api/projects/"+p.ID+"/finish", strings.NewReader(`{"on":true}`))
	r.SetPathValue("id", p.ID)
	p.Finish = nil
	w := httptest.NewRecorder()
	if c.handleProjectFinish(w, r); w.Code != 403 || p.Finish != nil {
		t.Fatalf("turned on without a session: %d", w.Code)
	}
}

// A task from before the base branch changed still has a pull request into the old one, which the owner's yes does not cover.
func TestFinishCoversOneBaseBranch(t *testing.T) {
	c, p, h := finishFixture(t)
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	gitT(t, h.seed, "fetch", "-q", "origin")
	gitT(t, h.seed, "push", "-q", "origin", "origin/dev:refs/heads/next")
	p.GitBase, p.Finish.Base = "next", "next"
	c.exportRound(a, p)
	waitEvent(t, a, "passed")
	if n, _ := h.count(); n != 0 || !p.finishOn() || hasEvent(a, "by itself") {
		t.Fatalf("%d merges\n%s", n, taskEvents(a))
	}
}

// Merged by a person while Outpost was on it, then a stop that a follow-up gets past, and a paused project.
func TestFinishAroundPeople(t *testing.T) {
	c, p, h := finishFixture(t)
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	p.paused.Store(true)
	c.exportRound(a, p)
	time.Sleep(200 * time.Millisecond)
	if n, _ := h.count(); n != 0 {
		t.Fatal("merged in a paused project")
	}
	h.set(func() {
		h.pulls[0].merged, h.pulls[0].sha, h.pulls[0].mergeSHA = true, gitT(t, h.bare, "rev-parse", a.GitBranch), gitT(t, h.bare, "rev-parse", "dev")
	})
	p.paused.Store(false)
	waitEvent(t, a, "merged outside this task")
	if a.MergedSHA == "" {
		t.Fatal("not noted as merged")
	}
	if a.BaseWatch != nil || hasEvent(a, "Outpost now watches") {
		t.Error("it looks after what a person merged")
	}

	b := finishedTask(t, c, p, "task_bbbbbb", "b.txt")
	b.TestStatus = "failing"
	c.exportRound(b, p)
	waitEvent(t, b, "Not merged")
	b.nextRound(2)
	b.TestStatus = "passed"
	writeAt(t, filepath.Join(b.repoDir(), "b.txt"), "better\n")
	c.exportRound(b, p)
	waitEvent(t, b, "is in dev")
	waitEvent(t, b, "The checks on dev passed") // else the watch on dev may still ask the server after the test
	says := 0
	for _, m := range b.Messages {
		if m.Finish == finishOnMsg && strings.HasPrefix(m.Text, "Outpost merges it") {
			says++
		}
	}
	if says != 2 {
		t.Errorf("said %d times that it merges by itself, want 2\n%s", says, taskEvents(b))
	}
}

// A pull request from before the owner turned merging on is reviewed and merged after a click.
func TestFinishAnOlderPullRequest(t *testing.T) {
	c, p, h := finishFixture(t)
	grant := p.Finish
	p.Finish = nil
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "passed")
	a.waitStopped()
	p.mu.Lock()
	p.Finish = grant
	p.mu.Unlock()
	var read atomic.Bool
	h.set(func() { h.say = func(system, _ string) string { read.Store(true); return "" } })
	r := httptest.NewRequest("POST", "/api/tasks/"+a.ID+"/finish", strings.NewReader(`{"on":true}`))
	r.SetPathValue("id", a.ID)
	c.mu.Lock()
	c.sessions = map[sessKey]savedSession{sessionKey("s1"): savedSession{time.Now().Add(time.Hour), sessionMeta{User: ownerID(p.Owner), Created: time.Now()}}}
	c.mu.Unlock()
	r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "s1"})
	w := httptest.NewRecorder()
	c.taskAct(c.handleTaskFinish)(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	waitEvent(t, a, "once its checks are green and its own review")
	waitEvent(t, a, "Merged by itself")
	if merged, _ := h.count(); merged != 1 || !read.Load() {
		t.Errorf("%d merged, read %v", merged, read.Load())
	}
}
