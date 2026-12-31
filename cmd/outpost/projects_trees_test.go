package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// treeProject is a project whose tasks each get a branch, cloned from devRemote with dev as its base.
func treeProject(t *testing.T, c *Controller) (p *Project, bare, seed string) {
	t.Helper()
	bare, seed = devRemote(t)
	p = testProjectIn(t, c, "proj_t", "Shed")
	os.Remove(p.repoDir())
	p.GitURL, p.GitBase = bare, "dev"
	if err := c.cloneProject(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	p.GitPush, p.GitTasks = true, true
	return p, bare, seed
}

func treeTask(t *testing.T, c *Controller, p *Project, id, prompt string) *Task {
	t.Helper()
	tk := gapTask(t, c, p, id, "", "planning")
	tk.Prompt, tk.repo, tk.Round = prompt, "", 1
	tk.GitBranch, tk.GitBase = taskBranch(prompt, id), p.GitBase
	if err := tk.makeDirs(); err != nil {
		t.Fatal(err)
	}
	return tk
}

// nextRound is a follow-up: the watch on the last round's checks may still look at the task.
func (t *Task) nextRound(n int) {
	t.mu.Lock()
	t.Round = n
	t.mu.Unlock()
}

// commitTo puts a file on a branch of the remote, as a person working elsewhere would.
func commitTo(t *testing.T, seed, branch, file, text string) {
	t.Helper()
	gitT(t, seed, "fetch", "-q", "origin")
	gitT(t, seed, "checkout", "-q", "-B", "other", "origin/"+branch)
	writeAt(t, filepath.Join(seed, file), text)
	gitT(t, seed, "add", "-A")
	gitT(t, seed, "commit", "-q", "-m", "edit "+file)
	gitT(t, seed, "push", "-q", "origin", "other:"+branch)
}

func readAt(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return "missing"
	}
	return string(b)
}

func prepare(t *testing.T, c *Controller, tk *Task) {
	t.Helper()
	if !c.prepareTree(context.Background(), tk) {
		t.Fatalf("%s got no files: %s", tk.ID, tk.Error)
	}
}

func TestEachTaskStartsFreshOnItsOwnBranch(t *testing.T) {
	c := testController(t)
	p, bare, seed := treeProject(t, c)
	commitTo(t, seed, "dev", "newer.txt", "after the clone") // the project was cloned before this

	a, b := treeTask(t, c, p, "task_aaaaaa", "Add a greeter, please"), treeTask(t, c, p, "task_bbbbbb", "Fix it")
	prepare(t, c, a)
	if readAt(t, filepath.Join(a.repoDir(), "newer.txt")) != "after the clone" || !a.Seeded || a.GitRound != 1 {
		t.Fatalf("task a did not start from the newest dev: %+v", listRepo(a.repoDir()))
	}
	if a.GitBranch != "outpost-add-a-greeter-please-aaaaaa" || !validBranch(a.GitBranch) {
		t.Fatalf("branch %q", a.GitBranch)
	}
	if _, err := os.Lstat(filepath.Join(a.repoDir(), ".git")); err == nil {
		t.Fatal("git's file is among the task's files")
	}
	// The project's own files follow, so the project chat reads the newest ones.
	if readAt(t, filepath.Join(p.repoDir(), "newer.txt")) != "after the clone" || p.GitParked != defaultGitBranch {
		t.Fatalf("the project's files did not follow; parked %q", p.GitParked)
	}
	prepare(t, c, b)

	writeAt(t, filepath.Join(a.repoDir(), "a.txt"), "a")
	writeAt(t, filepath.Join(b.repoDir(), "README.md"), "changed by b")
	if readAt(t, filepath.Join(b.repoDir(), "a.txt")) != "missing" || readAt(t, filepath.Join(a.repoDir(), "README.md")) != "hello\n" {
		t.Fatal("the tasks see each other's files")
	}
	c.exportRound(a, p)
	c.exportRound(b, p)
	for br, want := range map[string]string{a.GitBranch: "a.txt", b.GitBranch: "README.md"} {
		if got := gitT(t, bare, "diff", "--name-only", "dev..."+br); got != want {
			t.Errorf("%s changes %q, want %q", br, got, want)
		}
	}
	if gitT(t, bare, "branch", "--list", defaultGitBranch) != "" {
		t.Error("the shared branch was pushed too")
	}
	if got := taskEvents(a); !strings.Contains(got, "Started from the newest dev") || !strings.Contains(got, "pushed it to branch "+a.GitBranch) {
		t.Errorf("task a says %s", got)
	}

	// A follow-up stays on the branch, with what came into dev and onto the branch since.
	commitTo(t, seed, "dev", "later.txt", "later")
	commitTo(t, seed, a.GitBranch, "review.txt", "a person's fix")
	a.nextRound(2)
	prepare(t, c, a)
	for _, f := range []string{"a.txt", "later.txt", "review.txt"} {
		if readAt(t, filepath.Join(a.repoDir(), f)) == "missing" {
			t.Errorf("the follow-up lacks %s", f)
		}
	}
	writeAt(t, filepath.Join(a.repoDir(), "a.txt"), "a2")
	c.exportRound(a, p)
	if gitT(t, bare, "show", a.GitBranch+":a.txt") != "a2" || gitT(t, bare, "diff", "--name-only", "dev..."+a.GitBranch) != "a.txt\nreview.txt" {
		t.Error("the follow-up is not on the branch")
	}
	// Preparing the same round again (a changed plan, a restart) touches nothing.
	writeAt(t, filepath.Join(a.repoDir(), "half.txt"), "half")
	prepare(t, c, a)
	if readAt(t, filepath.Join(a.repoDir(), "half.txt")) != "half" {
		t.Error("the round's work was thrown away")
	}

	// Deleting the task takes its copy, git's record and the local branch; the pushed one stays.
	c.deleteTaskNow(a)
	if _, err := os.Stat(treeRecord(p, a)); err == nil || gitT(t, p.repoDir(), "for-each-ref", "refs/heads/"+a.GitBranch) != "" {
		t.Error("the deleted task's branch is still here")
	}
	if gitT(t, bare, "branch", "--list", a.GitBranch) == "" {
		t.Error("the pushed branch is gone")
	}
	// Git's own cleaning leaves the other task's copy alone, whose folder it cannot see.
	gitT(t, p.repoDir(), "gc", "--prune=now", "--quiet")
	gitT(t, p.repoDir(), "worktree", "prune", "--expire=now")
	if _, err := c.taskGit(context.Background(), p, b, "status"); err != nil {
		t.Errorf("after git's cleaning: %v", err)
	}
}

func TestTaskTreeKeepsWorkOnConflict(t *testing.T) {
	c := testController(t)
	p, _, seed := treeProject(t, c)
	a := treeTask(t, c, p, "task_aaaaaa", "x")
	prepare(t, c, a)
	writeAt(t, filepath.Join(a.repoDir(), "README.md"), "mine\n")
	c.exportRound(a, p)
	commitTo(t, seed, "dev", "README.md", "theirs\n")
	a.nextRound(2)
	prepare(t, c, a)
	if got := readAt(t, filepath.Join(a.repoDir(), "README.md")); got != "mine\n" {
		t.Fatalf("after a conflict the file is %q", got)
	}
	if st, _ := c.taskGit(context.Background(), p, a, "status", "--porcelain"); st != "" || !strings.Contains(taskEvents(a), "could not be merged without a conflict") {
		t.Fatalf("status %q, events %s", st, taskEvents(a))
	}
	// A git command that was killed left its lock: the next request clears it, and the round is committed.
	writeAt(t, filepath.Join(treeRecord(p, a), "index.lock"), "")
	writeAt(t, filepath.Join(a.repoDir(), "more.txt"), "more")
	c.exportRound(a, p)
	if st, err := c.taskGit(context.Background(), p, a, "status", "--porcelain"); st != "" || err != nil {
		t.Fatalf("not committed: %q %v", st, err)
	}
	// Work a failed request left uncommitted is never merged over.
	writeAt(t, filepath.Join(a.repoDir(), "wip.txt"), "wip")
	a.nextRound(3)
	prepare(t, c, a)
	if readAt(t, filepath.Join(a.repoDir(), "wip.txt")) != "wip" {
		t.Fatal("uncommitted work is gone")
	}
}

func TestTaskTreeWithoutTheRemote(t *testing.T) {
	c := testController(t)
	p, bare, _ := treeProject(t, c)
	if err := os.Rename(bare, bare+".away"); err != nil {
		t.Fatal(err)
	}
	a := treeTask(t, c, p, "task_aaaaaa", "x")
	prepare(t, c, a)
	if readAt(t, filepath.Join(a.repoDir(), "dev.txt")) != "dev\n" || !strings.Contains(taskEvents(a), "Could not get the newest dev") {
		t.Fatalf("events: %s", taskEvents(a))
	}
	// A base that was never fetched: the task fails with the reason, and can be tried again.
	b := treeTask(t, c, p, "task_bbbbbb", "x")
	b.GitBase = "nope"
	if c.prepareTree(context.Background(), b) || b.Status != "failed" || b.GitRound != 0 {
		t.Fatalf("%s %q", b.Status, b.Error)
	}
	os.Rename(bare+".away", bare)
	b.GitBase = "dev"
	// What a try that was cut off left behind is no obstacle.
	gitT(t, p.repoDir(), "worktree", "add", "-q", "--lock", "-b", b.GitBranch, filepath.Join(t.TempDir(), b.ID), "origin/main")
	writeAt(t, filepath.Join(b.repoDir(), "half.txt"), "half")
	prepare(t, c, b)
	if readAt(t, filepath.Join(b.repoDir(), "half.txt")) != "missing" || readAt(t, filepath.Join(b.repoDir(), "dev.txt")) != "dev\n" {
		t.Fatal("the second try did not start clean")
	}
}

// Work from before the switch is never lost: the project's files stay where they are while they hold any, and a task
// from before finds its branch again.
func TestSwitchToTaskBranchesKeepsOldWork(t *testing.T) {
	c := testController(t)
	p, bare, seed := treeProject(t, c)
	old := gapTask(t, c, p, "task_old", "", "done")
	old.repo = p.repoDir()
	writeAt(t, filepath.Join(p.repoDir(), "old.txt"), "old")
	commitTo(t, seed, "dev", "newer.txt", "n")

	a := treeTask(t, c, p, "task_aaaaaa", "x")
	prepare(t, c, a)
	if readAt(t, filepath.Join(p.repoDir(), "old.txt")) != "old" || p.GitParked != "" || readAt(t, filepath.Join(a.repoDir(), "old.txt")) != "missing" {
		t.Fatal("uncommitted work was moved")
	}
	p.GitPush = false
	c.exportRound(old, p) // committed, not pushed
	p.GitPush = true
	b := treeTask(t, c, p, "task_bbbbbb", "x")
	prepare(t, c, b)
	if readAt(t, filepath.Join(p.repoDir(), "old.txt")) != "old" || p.GitParked != "" {
		t.Fatal("unpushed work was moved")
	}
	gitT(t, p.repoDir(), "push", "-q", "origin", defaultGitBranch)
	gitT(t, p.repoDir(), "fetch", "-q")
	d := treeTask(t, c, p, "task_dddddd", "x")
	prepare(t, c, d)
	if p.GitParked != defaultGitBranch || readAt(t, filepath.Join(p.repoDir(), "newer.txt")) != "n" {
		t.Fatalf("with everything pushed the files should follow dev; parked %q", p.GitParked)
	}
	// The old task goes on, on the old branch.
	prepare(t, c, old)
	if p.GitParked != "" || readAt(t, filepath.Join(p.repoDir(), "old.txt")) != "old" {
		t.Fatal("the old task does not find its files")
	}
	writeAt(t, filepath.Join(p.repoDir(), "old2.txt"), "old2")
	c.exportRound(old, p)
	if gitT(t, bare, "show", defaultGitBranch+":old2.txt") != "old2" {
		t.Fatal("the old task no longer pushes to its branch")
	}
	// While one of those works, its files are left alone.
	old.Status = "planning"
	e := treeTask(t, c, p, "task_eeeeee", "x")
	prepare(t, c, e)
	if p.GitParked != "" {
		t.Fatal("the files moved under a task at work")
	}
}

// A CI fix of a task that works in the project's own files finds them again after they were parked on the base branch.
func TestCIFixAfterTheFilesWereParked(t *testing.T) {
	c, _ := headlessMux(t)
	allowLocalGit = true
	t.Cleanup(func() { allowLocalGit = false })
	p, bare, _ := treeProject(t, c)
	c.settings.AgentOff = true
	c.inferStub = func(_ context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		if strings.Contains(spec.Messages[0].Content, "<<<FILE") && strings.Contains(spec.Messages[len(spec.Messages)-1].Content, "failing checks") {
			return &InferenceOutput{Text: "<<<FILE old.txt>>>\nfixed\n<<<END>>>\n"}, nil
		}
		return nil, errors.New("stub")
	}
	old := gapTask(t, c, p, "task_old", "", "done")
	old.repo, old.Planner, old.Plan = p.repoDir(), "node:n", &Plan{Title: "x"}
	writeAt(t, filepath.Join(p.repoDir(), "old.txt"), "old\n")
	c.exportRound(old, p)
	sha := gitT(t, p.repoDir(), "rev-parse", "HEAD")
	prepare(t, c, treeTask(t, c, p, "task_aaaaaa", "x"))
	if p.GitParked == "" || readAt(t, filepath.Join(p.repoDir(), "old.txt")) != "missing" {
		t.Fatal("the files were not parked")
	}
	c.ciFixRun(context.Background(), old, p, sha, old.Round, "build", "log", 0, maxCIFixes, nil)
	if hasEvent(old, "CI fix skipped") || p.GitParked != "" || gitT(t, bare, "show", defaultGitBranch+":old.txt") != "fixed" {
		t.Fatalf("no fix: status %s, events %+v, parked %q, file %q", old.Status, old.Messages, p.GitParked, readAt(t, filepath.Join(p.repoDir(), "old.txt")))
	}
}

// Several tasks of one project run at the same time, start to commit.
func TestTasksOfOneProjectAtTheSameTime(t *testing.T) {
	c := testController(t)
	p, bare, _ := treeProject(t, c)
	const n = 6
	var wg sync.WaitGroup
	var tasks []*Task
	for i := range n {
		tasks = append(tasks, treeTask(t, c, p, fmt.Sprintf("task_00000%d", i), "Same words"))
	}
	for i, tk := range tasks {
		wg.Go(func() {
			if !c.prepareTree(context.Background(), tk) {
				t.Errorf("%s: %s", tk.ID, tk.Error)
				return
			}
			slot := c.taskSlot(tk)
			select {
			case slot <- struct{}{}:
			default:
				t.Errorf("%s waits for another task", tk.ID)
				return
			}
			writeAt(t, filepath.Join(tk.repoDir(), "README.md"), fmt.Sprint(i))
			c.exportRound(tk, p)
			<-slot
		})
	}
	wg.Wait()
	for i, tk := range tasks {
		if got := gitT(t, bare, "show", tk.GitBranch+":README.md"); got != fmt.Sprint(i) {
			t.Errorf("%s has %q", tk.GitBranch, got)
		}
	}
}

func TestTaskPullRequests(t *testing.T) {
	c := testController(t)
	p, bare, seed := treeProject(t, c)
	var mu sync.Mutex
	var posts []map[string]string
	merged, headSHA, mergeSHA := false, "", ""
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/user":
			io.WriteString(w, `{"login":"ann","id":7}`)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/pulls":
			var m map[string]string
			json.NewDecoder(r.Body).Decode(&m)
			posts = append(posts, m)
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"html_url":"https://github.com/o/r/pull/%d"}`, len(posts))
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/pulls/"):
			fmt.Fprintf(w, `{"merged":%v,"merge_commit_sha":%q,"head":{"sha":%q},"base":{"ref":"dev"}}`, merged, mergeSHA, headSHA)
		default:
			w.WriteHeader(404)
		}
	}))
	defer gh.Close()
	t.Setenv("OUTPOST_GITHUB_API", gh.URL)
	p.GitTokenEnc, _ = c.encrypt("tok")
	p.GitPR = true
	p.GitURL = "https://github.com/o/r.git" // git itself goes by the clone's own remote, the local one

	a := treeTask(t, c, p, "task_aaaaaa", "Paint it\nred")
	a.Title, a.TestStatus, a.Plan = "Red paint", "passed", &Plan{Note: "Paints it.", TestCommand: "make test"}
	prepare(t, c, a)
	writeAt(t, filepath.Join(a.repoDir(), "README.md"), "red\n")
	c.exportRound(a, p)
	if len(posts) != 1 || posts[0]["head"] != a.GitBranch || posts[0]["base"] != "dev" || posts[0]["title"] != "Red paint" || a.PR != "https://github.com/o/r/pull/1" || p.LastPR != a.PR {
		t.Fatalf("asked %v, task has %q\n%s", posts, a.PR, taskEvents(a))
	}
	if want := "Paints it.\n\n**Asked for**\n\n> Paint it\n> red\n\n**Tests:** passed (`make test`)\n\n---\nOpened by [Outpost]"; !strings.HasPrefix(posts[0]["body"], want) {
		t.Errorf("body %q", posts[0]["body"])
	}
	if got := gitT(t, bare, "log", "-1", "--format=%an <%ae> %cn", a.GitBranch); got != "ann <7+ann@users.noreply.github.com> Outpost" {
		t.Errorf("the commit is by %s", got)
	}

	// Its pull request is squashed into dev, and dev goes on in the same lines: the follow-up starts from there, and
	// its new pull request has only the new work.
	headSHA, merged = gitT(t, bare, "rev-parse", a.GitBranch), true
	// GitHub knows of the merge before the base that was fetched has it: the ordinary merge, never a step back.
	mergeSHA = strings.Repeat("ab", 20)
	a.nextRound(2)
	prepare(t, c, a)
	if readAt(t, filepath.Join(a.repoDir(), "README.md")) != "red\n" || a.PR == "" {
		t.Fatal("the merged work was taken out of the branch")
	}
	commitTo(t, seed, "dev", "README.md", "red\nand blue\n")
	mergeSHA = gitT(t, bare, "rev-parse", "dev")
	a.nextRound(3)
	prepare(t, c, a)
	if readAt(t, filepath.Join(a.repoDir(), "README.md")) != "red\nand blue\n" || a.PR != "" {
		t.Fatalf("after the merge: %q, pull request %q\n%s", readAt(t, filepath.Join(a.repoDir(), "README.md")), a.PR, taskEvents(a))
	}
	writeAt(t, filepath.Join(a.repoDir(), "green.txt"), "green")
	c.exportRound(a, p)
	if got := gitT(t, bare, "diff", "--name-only", "dev..."+a.GitBranch); got != "green.txt" || a.PR != "https://github.com/o/r/pull/2" {
		t.Fatalf("the second pull request %q changes %q\n%s", a.PR, got, taskEvents(a))
	}
}

func TestTaskBranchNames(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "outpost-123456",
		"日本語":                          "outpost-123456",
		"Fix: the /export button!":     "outpost-fix-the-export-button-123456",
		strings.Repeat("word ", 30):    "outpost-word-word-word-word-word-word-word-word-123456",
		strings.Repeat("x", 300):       "outpost-" + strings.Repeat("x", 40) + "-123456",
		"line one\nline two":           "outpost-line-one-123456",
		"-rf; $(touch /tmp/x) `id` ..": "outpost-rf-touch-tmp-x-id-123456",
	} {
		if got := taskBranch(in, "task_abc123456"); got != want || !validBranch(got) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// The switch over the API: who may use it, what it needs, and what a new task gets.
func TestTaskBranchesSetting(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	allowLocalGit = true
	t.Cleanup(func() { allowLocalGit = false })
	bare, _ := devRemote(t)
	url := string(mustJSON(t, bare))
	g.want(t, 400, "POST", "/api/projects", `{"name":"S","git_url":`+url+`,"git_tasks":true}`, "sB")
	g.want(t, 400, "POST", "/api/projects", `{"name":"S","git_push":true,"git_tasks":true}`, "sB")
	var out struct{ ID string }
	json.Unmarshal([]byte(g.want(t, 200, "POST", "/api/projects", `{"name":"S","git_url":`+url+`,"git_base":"dev","git_push":true}`, "sB")), &out)
	p := c.getProject(out.ID)
	path := "/api/projects/" + p.ID
	writeAt(t, filepath.Join(p.repoDir(), "own.txt"), "x")
	if got := g.want(t, 200, "POST", path, `{"git_tasks":true}`, "sB"); !p.GitTasks || !strings.Contains(got, "changes that are not committed") {
		t.Fatalf("%v %s", p.GitTasks, got)
	}
	g.want(t, 400, "POST", path, `{"git_push":false}`, "sB")
	if !p.GitPush {
		t.Fatal("a refused change was kept")
	}
	g.want(t, 409, "POST", path+"/file", `{"path":"a.txt","content":"x"}`, "sB")
	if !strings.Contains(g.want(t, 200, "GET", "/api/projects", "", "sB"), `"git_tasks":true`) {
		t.Error("the list does not say so")
	}
	if s := projectGuidance(p, true); !strings.Contains(s, "at the same time") || !strings.Contains(s, "newest commit of dev") {
		t.Errorf("the project chat is told %s", s)
	}

	cp := g.want(t, 200, "POST", path+"/duplicate", `{}`, "sB")
	json.Unmarshal([]byte(cp), &out)
	if q := c.getProject(out.ID); q.GitTasks || q.GitPush {
		t.Error("a duplicate pushes")
	}
	// Off again after the files followed the base branch: a file saved by hand goes onto the project's own branch.
	os.Remove(filepath.Join(p.repoDir(), "own.txt"))
	a := treeTask(t, c, p, "task_aaaaaa", "x")
	prepare(t, c, a)
	if p.GitParked == "" {
		t.Fatal("the files did not follow dev")
	}
	g.want(t, 200, "POST", path, `{"git_tasks":false,"git_push":false}`, "sB")
	g.want(t, 200, "POST", path+"/file", `{"path":"a.txt","content":"x"}`, "sB")
	if p.GitParked != "" || gitT(t, p.repoDir(), "branch", "--show-current") != defaultGitBranch {
		t.Error("the file was not saved on the project's branch")
	}
}

func TestStoppedTaskMakesNoTree(t *testing.T) {
	c := testController(t)
	p, _, _ := treeProject(t, c)
	a := treeTask(t, c, p, "task_aaaaaa", "x")
	c.taskSlot(a) <- struct{}{} // its last run is still ending
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if c.prepareTree(ctx, a) || a.GitRound != 0 || a.Status == "failed" {
		t.Fatalf("round %d, %s", a.GitRound, a.Status)
	}
	<-c.taskSlot(a)
	// Nobody edits files that are made again on the next try.
	if _, err := c.holdProject(a); err == nil || !strings.Contains(err.Error(), "did not get its copy") {
		t.Fatalf("a change by hand: %v", err)
	}
}

// A push the server refused is made up for by the next round, also when that one changes nothing.
func TestFailedPushIsPushedLater(t *testing.T) {
	for _, own := range []bool{true, false} {
		c := testController(t)
		p, bare, _ := treeProject(t, c)
		p.GitTasks = own
		a := treeTask(t, c, p, "task_aaaaaa", "Paint it red")
		if !own {
			a.GitBranch, a.GitBase, a.repo = "", "", p.repoDir()
		}
		prepare(t, c, a)
		branch, dir := p.GitBranch, p.repoDir()
		if own {
			branch, dir = a.GitBranch, a.repoDir()
		}
		c.exportRound(a, p) // no work at all: no branch
		writeAt(t, filepath.Join(dir, "red.txt"), "red")
		if err := os.Rename(bare, bare+".away"); err != nil {
			t.Fatal(err)
		}
		c.exportRound(a, p)
		if err := os.Rename(bare+".away", bare); err != nil {
			t.Fatal(err)
		}
		if got := gitT(t, bare, "branch", "--list", branch); got != "" {
			t.Fatalf("own %v: branch %q is there already", own, got)
		}
		a.nextRound(2)
		c.exportRound(a, p)
		if got := gitT(t, bare, "show", branch+":red.txt"); got != "red" {
			t.Errorf("own %v: the waiting commit was not pushed: %q\n%s", own, got, taskEvents(a))
		}
		before := len(a.Messages)
		c.exportRound(a, p)
		if got := a.Messages[before:]; len(got) != 1 || !strings.Contains(got[0].Text, "no commit") {
			t.Errorf("own %v: with everything pushed: %v", own, got)
		}
	}
}

// Commits others push to the branch while the task works are merged in, and never overwritten.
func TestPushAfterOthersPushed(t *testing.T) {
	for _, own := range []bool{true, false} {
		c := testController(t)
		p, bare, seed := treeProject(t, c)
		p.GitTasks = own
		a := treeTask(t, c, p, "task_aaaaaa", "Paint it red")
		if !own {
			a.GitBranch, a.GitBase, a.repo = "", "", p.repoDir()
		}
		prepare(t, c, a)
		branch, dir := p.GitBranch, p.repoDir()
		if own {
			branch, dir = a.GitBranch, a.repoDir()
		}
		writeAt(t, filepath.Join(dir, "red.txt"), "red")
		c.exportRound(a, p)
		commitTo(t, seed, branch, "theirs.txt", "theirs")
		theirs := gitT(t, bare, "rev-parse", branch)
		writeAt(t, filepath.Join(dir, "blue.txt"), "blue")
		a.nextRound(2)
		c.exportRound(a, p)
		if gitT(t, bare, "show", branch+":blue.txt") != "blue" || gitT(t, bare, "merge-base", theirs, branch) != theirs || readAt(t, filepath.Join(dir, "theirs.txt")) != "theirs" {
			t.Errorf("own %v: both are not there\n%s", own, taskEvents(a))
		}

		commitTo(t, seed, branch, "red.txt", "theirs too")
		theirs = gitT(t, bare, "rev-parse", branch)
		writeAt(t, filepath.Join(dir, "red.txt"), "redder")
		a.nextRound(3)
		c.exportRound(a, p)
		if gitT(t, bare, "rev-parse", branch) != theirs || readAt(t, filepath.Join(dir, "red.txt")) != "redder" || !strings.Contains(taskEvents(a), "conflict with this work") {
			t.Errorf("own %v: after a conflict\n%s", own, taskEvents(a))
		}
	}
}

// A merge that a restart cut off in the project's own files is taken back, and never committed as it is.
func TestCutOffMerge(t *testing.T) {
	c := testController(t)
	p, bare, seed := treeProject(t, c)
	p.GitTasks = false
	a := treeTask(t, c, p, "task_aaaaaa", "Paint it red")
	a.GitBranch, a.GitBase, a.repo = "", "", p.repoDir()
	writeAt(t, filepath.Join(p.repoDir(), "README.md"), "red\n")
	c.exportRound(a, p)
	commitTo(t, seed, p.GitBranch, "README.md", "theirs\n")
	theirs := gitT(t, bare, "rev-parse", p.GitBranch)
	writeAt(t, filepath.Join(p.repoDir(), "README.md"), "redder\n")
	gitT(t, p.repoDir(), "commit", "-qam", "ours")
	gitT(t, p.repoDir(), "fetch", "-q", "origin")
	ctx := context.Background()
	if _, err := c.git(ctx, p, p.repoDir(), append(append([]string{}, gitWho...), "merge", "origin/"+p.GitBranch)...); err == nil || !c.halfMerged(p, a) {
		t.Fatal("no conflict")
	}
	c.exportRound(a, p)
	if gitT(t, bare, "rev-parse", p.GitBranch) != theirs || !strings.Contains(taskEvents(a), "cut off") {
		t.Errorf("a half merge was committed\n%s", taskEvents(a))
	}
	c.dropMerge(ctx, p, a)
	if c.halfMerged(p, a) || readAt(t, filepath.Join(p.repoDir(), "README.md")) != "redder\n" {
		t.Error("the merge was not taken back")
	}
}
