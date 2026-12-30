package main

import (
	"context"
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

// mergedPull is the answer of a stand-in GitHub about the one pull request.
type mergedPull struct {
	sync.Mutex
	merged, down      bool
	head, merge, base string
}

// mergedTask is a finished task whose work went to its branch and was squashed into dev through a pull request.
func mergedTask(t *testing.T) (c *Controller, p *Project, a *Task, st *mergedPull, seed string) {
	t.Helper()
	c = testController(t)
	p, bare, seed := treeProject(t, c)
	st = &mergedPull{base: "dev"}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.Lock()
		defer st.Unlock()
		switch {
		case st.down:
			w.WriteHeader(502)
		case r.URL.Path == "/user":
			io.WriteString(w, `{"login":"ann","id":7}`)
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/pulls":
			w.WriteHeader(201)
			io.WriteString(w, `{"html_url":"https://github.com/o/r/pull/1"}`)
		case r.URL.Path == "/repos/o/r/pulls/1":
			fmt.Fprintf(w, `{"merged":%v,"merge_commit_sha":%q,"head":{"sha":%q},"base":{"ref":%q}}`, st.merged, st.merge, st.head, st.base)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(gh.Close)
	t.Setenv("OUTPOST_GITHUB_API", gh.URL)
	p.GitTokenEnc, _ = c.encrypt("tok")
	p.GitPR = true
	p.GitURL = "https://github.com/o/r.git"

	// The repository ignores *.log, and the task's own work has a folder.
	commitTo(t, seed, "dev", ".gitignore", "*.log\n")
	a = treeTask(t, c, p, "task_aaaaaa", "Paint it")
	prepare(t, c, a)
	os.MkdirAll(filepath.Join(a.repoDir(), "sub"), 0o755)
	writeAt(t, filepath.Join(a.repoDir(), "sub", "red.txt"), "red\n")
	c.exportRound(a, p)
	set(a, func() { a.Status = "done" }) // the watch on its checks is already looking at it
	if a.PR == "" {
		t.Fatalf("no pull request: %s", taskEvents(a))
	}
	head := gitT(t, bare, "rev-parse", a.GitBranch)
	commitTo(t, seed, "dev", "sub/red.txt", "red\n") // the squash
	st.head, st.merge, st.merged = head, gitT(t, bare, "rev-parse", "dev"), true
	writeAt(t, filepath.Join(a.dir, "result.zip"), "zip")
	return c, p, a, st, seed
}

// set changes a task as the program does, under its lock.
func set(t *Task, change func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	change()
}

// weekLater sweeps once to see the merge and again after the week.
func weekLater(c *Controller) {
	now := time.Now()
	c.tidyTrees(context.Background(), now)
	c.tidyTrees(context.Background(), now.Add(treeKeep+time.Minute))
}

func TestMergedTaskCopyIsRemovedAndComesBack(t *testing.T) {
	c, _, a, st, _ := mergedTask(t)
	now := time.Now()
	c.tidyTrees(context.Background(), now)
	c.tidyTrees(context.Background(), now.Add(treeKeep-time.Hour))
	if a.TreeGone || !copyThere(a.repoDir()) {
		t.Fatal("removed before the week was over")
	}
	c.tidyTrees(context.Background(), now.Add(treeKeep+time.Minute))
	if !a.TreeGone || copyThere(a.repoDir()) || copyThere(filepath.Join(a.dir, "result.zip")) {
		t.Fatalf("not removed: %v %s", a.TreeGone, taskEvents(a))
	}

	// Reading a file brings the copy back, without the remote.
	st.Lock()
	st.down = true
	st.Unlock()
	r := httptest.NewRequest("GET", "/api/tasks/x/file?path=sub/red.txt", nil)
	r.SetPathValue("id", a.ID)
	w := httptest.NewRecorder()
	c.withTree(c.handleTaskFile)(w, r)
	if w.Code != 200 || w.Body.String() != "red\n" || a.TreeGone {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	// And the week starts anew.
	c.tidyTrees(context.Background(), time.Now().Add(treeKeep-time.Hour))
	if a.TreeGone {
		t.Fatal("removed again at once")
	}
}

func TestFollowUpOnARemovedCopy(t *testing.T) {
	c, p, a, _, seed := mergedTask(t)
	weekLater(c)
	if !a.TreeGone {
		t.Fatalf("not removed: %s", taskEvents(a))
	}
	commitTo(t, seed, "dev", "later.txt", "later")
	a.nextRound(2)
	prepare(t, c, a)
	if readAt(t, filepath.Join(a.repoDir(), "later.txt")) != "later" || readAt(t, filepath.Join(a.repoDir(), "sub", "red.txt")) != "red\n" || a.PR != "" || a.TreeGone {
		t.Fatalf("the follow-up got %+v, pull request %q\n%s", listRepo(a.repoDir()), a.PR, taskEvents(a))
	}
	writeAt(t, filepath.Join(a.repoDir(), "green.txt"), "green")
	c.exportRound(a, p)
	if a.PR == "" {
		t.Fatalf("no second pull request: %s", taskEvents(a))
	}
}

func TestCopyIsKeptWhenAnythingIsUnclear(t *testing.T) {
	commit := func(t *testing.T, c *Controller, p *Project, a *Task) {
		gitT(t, p.repoDir(), "--git-dir="+treeRecord(p, a), "--work-tree="+a.repoDir(), "add", "-A")
		gitT(t, p.repoDir(), "--git-dir="+treeRecord(p, a), "--work-tree="+a.repoDir(), "commit", "-q", "-m", "not pushed")
	}
	type setup func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull)
	write := func(name string) setup {
		return func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			os.MkdirAll(filepath.Dir(filepath.Join(a.repoDir(), name)), 0o755)
			writeAt(t, filepath.Join(a.repoDir(), name), "only here")
		}
	}
	status := func(s string) setup {
		return func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			set(a, func() { a.Status = s })
		}
	}
	cases := map[string]setup{
		"a changed file":  write("sub/red.txt"),
		"a new file":      write("new.txt"),
		"an ignored file": write("sub/run.log"),
		"a nested .git":   write("sub/.git/config"),
		"a deleted file": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			os.Remove(filepath.Join(a.repoDir(), "sub", "red.txt"))
		},
		"a commit that is not pushed": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			write("new.txt")(t, c, p, a, st)
			commit(t, c, p, a)
		},
		"a half merge": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			writeAt(t, filepath.Join(treeRecord(p, a), "MERGE_HEAD"), st.head+"\n")
		},
		"git's record gone": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			os.RemoveAll(treeRecord(p, a))
		},
		"server unreachable": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { st.down = true },
		"not merged":         func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { st.merged = false },
		"merged elsewhere":   func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { st.base = "other" },
		"head unknown": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			st.head = strings.Repeat("cd", 20)
		},
		"no head": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { st.head = "" },
		"merge not in base": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			st.merge = strings.Repeat("ab", 20)
		},
		"the remote gone": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			gitT(t, p.repoDir(), "remote", "set-url", "origin", filepath.Join(t.TempDir(), "nothing"))
		},
		"no pull request":        func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { set(a, func() { a.PR = "" }) },
		"still planning":         status("planning"),
		"asking":                 status("awaiting_answers"),
		"waiting to be approved": status("awaiting_approval"),
		"failed":                 status("failed"),
		"cancelled":              status("cancelled"),
		"interrupted":            status("interrupted"),
		"paused":                 status("paused_cap"),
		"a round not prepared":   func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { a.nextRound(2) },
		"a run under way": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) {
			set(a, func() { a.done = make(chan struct{}) })
		},
		"its files in use":  func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { c.taskSlot(a) <- struct{}{} },
		"a request at work": func(t *testing.T, c *Controller, p *Project, a *Task, st *mergedPull) { a.actMu.Lock() },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			c, p, a, st, _ := mergedTask(t)
			// The merge is seen first, so that each case is refused by the check before removal.
			c.tidyTrees(context.Background(), time.Now())
			if a.TreeMerged != a.PR {
				t.Fatalf("the merge was not seen: %s", taskEvents(a))
			}
			st.Lock()
			spoil(t, c, p, a, st)
			st.Unlock()
			c.tidyTrees(context.Background(), time.Now().Add(treeKeep+time.Minute))
			if a.TreeGone || !copyThere(a.repoDir()) || !copyThere(filepath.Join(a.dir, "result.zip")) {
				t.Fatalf("the copy was removed (%s)", taskEvents(a))
			}
		})
	}
}

func copyThere(p string) bool { _, err := os.Stat(p); return err == nil }

// An older version knows nothing of the mark: it saves the task without it, or it is rolled back to.
func TestRemovedCopyWithoutItsMarkAndBeforeARollback(t *testing.T) {
	t.Cleanup(func() { noTreeTidy.Store(false) })
	c, _, a, _, _ := mergedTask(t)
	weekLater(c)
	set(a, func() { a.TreeGone = false })
	if err := c.restoreTree(context.Background(), a); err != nil || readAt(t, filepath.Join(a.repoDir(), "sub", "red.txt")) != "red\n" {
		t.Fatal("without the mark:", err)
	}

	c, _, a, _, _ = mergedTask(t)
	weekLater(c)
	if err := c.restoreAllTrees(context.Background()); err != nil || a.TreeGone || !copyThere(a.repoDir()) {
		t.Fatal("before a rollback:", err)
	}
	c.tidyTrees(context.Background(), time.Now().Add(2*treeKeep))
	if a.TreeGone {
		t.Fatal("removed again while the controller goes back")
	}
}
