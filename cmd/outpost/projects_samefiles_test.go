package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSameFiles(t *testing.T) {
	for _, x := range []struct{ a, b, want string }{
		{"a.go b.go", "b.go c.go", "b.go"}, {"a.go", "a.go.txt", ""}, {"web/app.js", "web", "web/app.js"}, {"web", "web/app.js", "web"}, {"webs/a", "web", ""}, {"a", "", ""},
	} {
		if got := strings.Join(sameFiles(strings.Fields(x.a), strings.Fields(x.b)), " "); got != x.want {
			t.Errorf("%q and %q: %q, want %q", x.a, x.b, got, x.want)
		}
	}
	tk := &Task{PRFrom: 2, Plan: &Plan{Subtasks: []PlanSubtask{{Files: []string{"./a.go", "/b.go"}}}, Delete: []string{"old/"}, Rename: []PlanRename{{From: "x", To: "y"}}}, Touched: []string{"a.go", "t.go"},
		Messages: []TaskMessage{{Kind: "result", Round: 1, Files: []string{"merged.go"}}, {Kind: "result", Round: 2, Files: []string{"open.go"}}}}
	if got := tk.waitFilesLocked(); !slices.Equal(got, []string{"a.go", "b.go", "old", "open.go", "t.go", "x", "y"}) {
		t.Errorf("%q", got)
	}
}

// fileTask is a task on a branch of its own whose plan, which is approved, changes files.
func fileTask(t *testing.T, c *Controller, p *Project, id, files string) *Task {
	tk := treeTask(t, c, p, id, "Change "+files)
	tk.mu.Lock()
	tk.Status, tk.Plan = "running", &Plan{Subtasks: []PlanSubtask{{ID: "s", Files: strings.Fields(files)}}}
	tk.mu.Unlock()
	return tk
}

func fastWaits(t *testing.T) {
	a, b, d := fileWaitPoll, pullAskMin, pullAskMax
	fileWaitPoll, pullAskMin, pullAskMax = 5*time.Millisecond, 10*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { fileWaitPoll, pullAskMin, pullAskMax = a, b, d })
}

func fileWaitOf(tk *Task) (string, FileWait) {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.FileWait == nil {
		return tk.Status, FileWait{}
	}
	return tk.Status, *tk.FileWait
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(testPatience); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never: %s", what)
}

func (t *Task) end(status, pr string) {
	t.mu.Lock()
	t.Status, t.PR = status, pr
	t.mu.Unlock()
}

// Plans that are ready at the same moment: one passes, the others wait, and each goes on when nobody has the files.
func TestTasksWithTheSameFilesTakeTurns(t *testing.T) {
	fastWaits(t)
	c := testController(t)
	p, _, _ := treeProject(t, c)
	other := fileTask(t, c, p, "task_other1", "docs/x.md")
	if w := c.takeFiles(other, nil); w != nil {
		t.Fatalf("%+v", w)
	}
	var mu sync.Mutex
	at, most, order := 0, 0, 0
	var wg sync.WaitGroup
	var same []*Task
	for i := range 6 {
		same = append(same, fileTask(t, c, p, fmt.Sprintf("task_same0%d", i), fmt.Sprintf("app.go own%d.go", i)))
	}
	for _, tk := range same {
		wg.Go(func() {
			if !c.waitForFiles(context.Background(), p, tk) {
				t.Error("stopped")
			}
			mu.Lock()
			at++
			most, order = max(most, at), order+1
			mu.Unlock()
			time.Sleep(3 * time.Millisecond)
			mu.Lock()
			at--
			mu.Unlock()
			tk.end("done", "")
		})
	}
	wg.Wait()
	if most != 1 || order != 6 {
		t.Errorf("%d at the same time, %d ran", most, order)
	}
}

func TestTaskWaitsForThePullRequestWithItsFiles(t *testing.T) {
	fastWaits(t)
	c := testController(t)
	p, _, seed := treeProject(t, c)
	var mu sync.Mutex
	state, asked := `"state":"open","merged":false`, 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked++
		fmt.Fprintf(w, `{%s,"base":{"ref":"dev"}}`, state)
	}))
	defer gh.Close()
	t.Setenv("OUTPOST_GITHUB_API", gh.URL)
	p.GitTokenEnc, _ = c.encrypt("tok")
	p.GitURL = "https://github.com/o/r.git"
	const pr = "https://github.com/o/r/pull/1"
	a, b := fileTask(t, c, p, "task_aaaaaa", "README.md"), fileTask(t, c, p, "task_bbbbbb", "README.md b.go")
	prepare(t, c, a)
	prepare(t, c, b)
	if w := c.takeFiles(a, nil); w != nil {
		t.Fatal(w)
	}
	ran := make(chan bool, 1)
	go func() {
		ran <- c.waitForFiles(context.Background(), p, b) && b.waitedForFiles()
	}()
	eventually(t, "b waits for a", func() bool { st, w := fileWaitOf(b); return st == "queued" && w.Task == a.ID && w.PR == "" })
	if si := taskStatusItem(b); si.State != "working" || !strings.Contains(si.Line, "Waiting for the task") {
		t.Errorf("%+v", si)
	}
	a.end("done", pr)
	eventually(t, "b waits for the pull request", func() bool { _, w := fileWaitOf(b); return w.PR == pr })
	b.mu.Lock()
	needs := b.summaryLocked().NeedsYou
	b.mu.Unlock()
	if si := taskStatusItem(b); !needs || si.State != "needs" || !strings.Contains(si.Line, pr) {
		t.Errorf("%v %+v", needs, si)
	}
	eventually(t, "a notification", func() bool {
		c.nt.mu.Lock()
		defer c.nt.mu.Unlock()
		return len(c.nt.recent) == 1 && c.nt.recent[0].Event == "question" && strings.Contains(c.nt.recent[0].Message, pr)
	})
	// a follow-up on a's branch does not wait for b, which waits for a
	a.mu.Lock()
	a.Round, a.Status = 2, "running"
	a.mu.Unlock()
	if w := c.takeFiles(a, nil); w != nil {
		t.Fatalf("they wait for each other: %+v", w)
	}
	a.end("done", pr)
	select {
	case <-ran:
		t.Fatal("started while the pull request is open")
	case <-time.After(100 * time.Millisecond):
	}
	commitTo(t, seed, "dev", "README.md", "changed by a\n")
	mu.Lock()
	state = `"state":"closed","merged":true`
	mu.Unlock()
	if !<-ran {
		t.Fatal("did not go on")
	}
	if st, w := fileWaitOf(b); st != "running" || w.Task != "" {
		t.Errorf("%s %+v", st, w)
	}
	c.updateTree(context.Background(), p, b)
	if got := readAt(t, filepath.Join(b.repoDir(), "README.md")); got != "changed by a\n" {
		t.Errorf("b starts from %q", got)
	}
	// a third one finds it merged and does not say that it waits
	a.end("done", pr)
	b.end("failed", "")
	mu.Lock()
	asked = 0
	mu.Unlock()
	d := fileTask(t, c, p, "task_dddddd", "README.md")
	if !c.waitForFiles(context.Background(), p, d) || strings.Contains(taskEvents(d), "Waiting") || d.waitedForFiles() || asked != 0 {
		t.Errorf("asked %d: %s", asked, taskEvents(d))
	}
}

func TestWaitingTaskCanBeStartedOrStopped(t *testing.T) {
	fastWaits(t)
	c := testController(t)
	p, _, _ := treeProject(t, c)
	a, b := fileTask(t, c, p, "task_aaaaaa", "x.go"), fileTask(t, c, p, "task_bbbbbb", "x.go")
	c.takeFiles(a, nil)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/tasks/{id}/start-now", c.handleStartNow)
	if w := chatDo(m, "POST", "/api/tasks/"+b.ID+"/start-now", ""); w.Code != 409 {
		t.Errorf("it does not wait: %d", w.Code)
	}
	ctx, stop := context.WithCancel(context.Background())
	ran := make(chan bool, 1)
	wait := func() {
		ran <- c.waitForFiles(ctx, p, b)
	}
	go wait()
	eventually(t, "b waits", func() bool { _, w := fileWaitOf(b); return w.Task == a.ID })
	stop()
	if <-ran {
		t.Fatal("a stopped task went on")
	}
	if _, w := fileWaitOf(b); w.Task != "" {
		t.Error("it still says that it waits")
	}
	ctx = context.Background()
	b.setStatus("running")
	go wait()
	eventually(t, "b waits again", func() bool { _, w := fileWaitOf(b); return w.Task == a.ID })
	if w := chatDo(m, "POST", "/api/tasks/"+b.ID+"/start-now", ""); w.Code != 200 || !<-ran {
		t.Fatalf("start now: %d", w.Code)
	}
	// a restart: the one that was at work keeps its files, whichever resumes first
	a.mu.Lock()
	a.Status, a.AutoResume = "interrupted", true
	a.mu.Unlock()
	d := fileTask(t, c, p, "task_dddddd", "x.go")
	b.end("done", "")
	if w := c.takeFiles(d, nil); w == nil || w.Task != a.ID {
		t.Errorf("%+v", w)
	}
}

// pullServer is a project's server that answers for pull request n.
func pullServer(t *testing.T, c *Controller, p *Project, answer func(n string, w http.ResponseWriter)) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(path.Base(r.URL.Path), w) }))
	t.Cleanup(gh.Close)
	t.Setenv("OUTPOST_GITHUB_API", gh.URL)
	p.GitTokenEnc, _ = c.encrypt("tok")
	p.GitURL = "https://github.com/o/r.git"
}

func pullLink(n int) string { return fmt.Sprintf("https://github.com/o/r/pull/%d", n) }

// Pull requests that are merged, gone or impossible to look up hold nobody up and are not told to the person.
func TestOldPullRequestsHoldNobodyUp(t *testing.T) {
	c := testController(t) // with the real times: a second look would come after a minute
	p, _, _ := treeProject(t, c)
	pullServer(t, c, p, func(n string, w http.ResponseWriter) {
		switch n {
		case "1", "2", "3":
			fmt.Fprint(w, `{"state":"closed","merged":true}`)
		case "4":
			w.WriteHeader(404)
		case "5":
			w.WriteHeader(401)
		}
	})
	for i := range 6 {
		link := pullLink(i + 1)
		if i == 5 {
			link = "https://example.com/older/remote/pull/6"
		}
		fileTask(t, c, p, fmt.Sprintf("task_old00%d", i), "go.mod").end("done", link)
	}
	run := func(id string) *Task {
		tk := fileTask(t, c, p, id, "go.mod")
		ctx, stop := context.WithTimeout(context.Background(), 4*time.Second)
		defer stop()
		if !c.waitForFiles(ctx, p, tk) || strings.Contains(taskEvents(tk), "Waiting") {
			t.Fatalf("%s waited: %s", id, taskEvents(tk))
		}
		return tk
	}
	run("task_new001").end("done", "")
	p.GitTokenEnc = ""
	run("task_new002")
}

func TestStopWhileThePullRequestIsLookedUp(t *testing.T) {
	fastWaits(t)
	c := testController(t)
	p, _, _ := treeProject(t, c)
	b := fileTask(t, c, p, "task_bbbbbb", "x.go")
	ctx, stop := context.WithCancel(context.Background())
	pullServer(t, c, p, func(_ string, w http.ResponseWriter) {
		stop()
		b.setStatus("cancelled")
		w.WriteHeader(502)
	})
	fileTask(t, c, p, "task_aaaaaa", "x.go").end("done", pullLink(1))
	if c.waitForFiles(ctx, p, b) || strings.Contains(taskEvents(b), "Waiting") {
		t.Error(taskEvents(b))
	}
	if st, _ := fileWaitOf(b); st != "cancelled" {
		t.Error(st)
	}
}

func TestWaitForAPullRequestIsToldOnce(t *testing.T) {
	fastWaits(t)
	c := testController(t)
	p, _, _ := treeProject(t, c)
	pullServer(t, c, p, func(_ string, w http.ResponseWriter) { w.WriteHeader(502) })
	fileTask(t, c, p, "task_aaaaaa", "x.go").end("done", pullLink(1))
	b := fileTask(t, c, p, "task_bbbbbb", "x.go")
	for range 2 { // as after a restart
		ctx, stop := context.WithCancel(context.Background())
		ran := make(chan bool, 1)
		go func() { ran <- c.waitForFiles(ctx, p, b) }()
		eventually(t, "b waits", func() bool { _, w := fileWaitOf(b); return w.PR != "" && w.Unsure })
		stop()
		<-ran
		b.setStatus("interrupted")
	}
	if n := strings.Count(taskEvents(b), "Waiting for you to merge"); n != 1 {
		t.Errorf("told %d times", n)
	}
	// one that has work on its branch is tried again without waiting for the merge
	b.mu.Lock()
	b.Touched = []string{"x.go"}
	b.mu.Unlock()
	if w := c.takeFiles(b, nil); w != nil {
		t.Errorf("%+v", w)
	}
}

func TestWaitDoesNotShowAnotherPersonsTask(t *testing.T) {
	c := testController(t)
	p, _, _ := treeProject(t, c)
	a, b := fileTask(t, c, p, "task_aaaaaa", "x.go secret.go"), fileTask(t, c, p, "task_bbbbbb", "x.go")
	a.Owner, a.Title = "user_else", "Private words"
	c.takeFiles(a, nil)
	for _, pr := range []string{"", pullLink(1)} {
		if pr != "" {
			a.end("done", pr)
		}
		w := c.takeFiles(b, nil)
		if w == nil {
			t.Fatal("no wait")
		}
		j, _ := json.Marshal(w)
		if s := string(j) + w.text(); strings.Contains(s, "Private") || strings.Contains(s, "secret") || strings.Contains(s, a.ID) || strings.Contains(s, "pull/1") || !w.Other {
			t.Errorf("%s", s)
		}
	}
}
