package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// baseFixture is a project that merges by itself, with a planner that answers a repair with these files, and a task
// whose work is done.
func baseFixture(t *testing.T, answer string) (*Controller, *Project, *finishHub, *Task, *atomic.Value) {
	c, p, h := finishFixture(t)
	c.settings.AgentOff = true
	c.nodes = map[string]*NodeRec{"n": {ID: "n", Name: "gpu-box", LoadPrefs: &ModelLoad{Name: "m", Ctx: 32768}}}
	c.lives = hbLives(map[string]*Heartbeat{"n": {LoadedModel: "m", InferenceRdy: true}})
	asked := &atomic.Value{}
	asked.Store("")
	c.inferStub = func(_ context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		asked.Store(spec.Messages[len(spec.Messages)-1].Content)
		return &InferenceOutput{Text: answer}, nil
	}
	tk := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	tk.Planner, tk.Plan = "node:n", &Plan{Title: "x"}
	t.Cleanup(func() { ciWatching.Delete(tk.ID); stopTaskAndWait(tk) })
	return c, p, h, tk, asked
}

const repairAnswer = "<<<FILE repair.txt>>>\nrepaired\n<<<END>>>\n"

func TestBaseTurnsRedAndIsRepaired(t *testing.T) {
	c, p, h, tk, asked := baseFixture(t, repairAnswer)
	h.mergeChecks = []string{"failure"}
	c.exportRound(tk, p)
	waitEvent(t, tk, "The checks on dev passed after pull request #2")
	h.set(func() {
		if len(h.merges) != 2 || len(h.pulls) != 2 || h.pulls[1].title != "Fix the checks on dev after #1" {
			t.Errorf("%d merges, pulls %+v", len(h.merges), h.pulls)
		}
		if got := strings.Join(h.asked, " "); got != "/actions/runs/5/rerun-failed-jobs" {
			t.Errorf("run again: %q", got)
		}
	})
	if gitT(t, h.bare, "show", "dev:repair.txt") != "repaired" || gitT(t, h.bare, "show", "dev:a.txt") != "new" {
		t.Error("dev does not have both")
	}
	for _, want := range []string{"undefined: Foo", "+new", "Change a.txt"} { // the log, the change and what it was for
		if !strings.Contains(asked.Load().(string), want) {
			t.Errorf("the planner was not shown %q:\n%s", want, asked.Load())
		}
	}
	if tk.Round != 2 || tk.BaseWatch != nil || tk.CIBack != nil || tk.Status != "done" {
		t.Errorf("round %d, watch %+v, back %+v, %s", tk.Round, tk.BaseWatch, tk.CIBack, tk.Status)
	}
}

func TestBaseThatWasRedBeforeIsLeftAlone(t *testing.T) {
	c, p, h, tk, _ := baseFixture(t, repairAnswer)
	h.mergeChecks = []string{"failure"}
	h.checks[gitT(t, h.bare, "rev-parse", "dev")] = "failure"
	c.exportRound(tk, p)
	waitEvent(t, tk, "as they did before pull request #1 was merged")
	if m, o := h.count(); m != 1 || o != 1 || len(h.asked) != 0 {
		t.Errorf("%d merges, %d pull requests, asked %v", m, o, h.asked)
	}
}

func TestBaseRepairsAreLimited(t *testing.T) {
	c, p, h, tk, _ := baseFixture(t, "")
	n := atomic.Int32{}
	c.inferStub = func(context.Context, string, InferenceSpec) (*InferenceOutput, error) {
		return &InferenceOutput{Text: strings.Replace(repairAnswer, "\nrepaired", "\ntry "+string(rune('0'+n.Add(1))), 1)}, nil
	}
	h.mergeChecks = []string{"failure", "failure", "failure", "failure", "failure"}
	c.exportRound(tk, p)
	waitEvent(t, tk, "dev is still red after pull request #4")
	if m, _ := h.count(); m != 1+maxBaseFixes || n.Load() != maxBaseFixes {
		t.Errorf("%d merges after %d repairs", m, n.Load())
	}
	if !hasEvent(tk, "after 3 repairs") || tk.BaseWatch == nil {
		t.Error(taskEvents(tk))
	}
	// "Look again" goes on with the newest commit.
	h.set(func() { h.checks = map[string]string{} })
	rec := pressFinish(c, tk, `{"on":true}`)
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	waitEvent(t, tk, "The checks on dev passed after pull request #4")
	if tk.BaseWatch != nil {
		t.Error("the watch is kept")
	}
}

func TestRepairThatChangesNothingAsksForALook(t *testing.T) {
	c, p, h, tk, _ := baseFixture(t, "I see no reason.")
	h.mergeChecks = []string{"failure"}
	c.exportRound(tk, p)
	waitEvent(t, tk, "dev is still red after pull request #1")
	if m, o := h.count(); m != 1 || o != 1 || tk.Status != "done" || tk.CIFixRun != 0 {
		t.Errorf("%d merges, %d pull requests, %s", m, o, tk.Status)
	}
}

func TestCancelledBaseChecksGoOnWithTheNewerCommit(t *testing.T) {
	c, p, h, tk, _ := baseFixture(t, repairAnswer)
	h.mergeChecks = []string{""}
	c.exportRound(tk, p)
	waitEventOnly(t, tk, "Pull request #1 is in dev")
	merged := gitT(t, h.bare, "rev-parse", "dev")
	commitTo(t, h.seed, "dev", "other.txt", "x\n")
	h.set(func() { h.checks[merged] = "cancelled" })
	waitEvent(t, tk, "The checks on dev passed after pull request #1")
	if m, _ := h.count(); m != 1 {
		t.Errorf("%d merges", m)
	}
}

// A newer commit that repaired the branch needs no second repair, and one task at a time repairs it.
func TestBaseRepairedByOthers(t *testing.T) {
	c, p, h, tk, _ := baseFixture(t, repairAnswer)
	h.mergeChecks = []string{""}
	c.exportRound(tk, p)
	waitEventOnly(t, tk, "Pull request #1 is in dev")
	merged := gitT(t, h.bare, "rev-parse", "dev")
	commitTo(t, h.seed, "dev", "other.txt", "x\n")
	h.set(func() { h.checks[merged] = "failure" })
	waitEvent(t, tk, "and pass again on the newer commit")

	other := &Task{ID: "task_cccccc", ProjectID: p.ID, Title: "Other", Owner: tk.Owner, Round: 2, BaseFixIn: 2, BaseFixes: 1, MergedSHA: "x", Status: "fixing"}
	c.tasks[other.ID] = other
	b := finishedTask(t, c, p, "task_bbbbbb", "b.txt")
	b.Planner, b.Plan = "node:n", &Plan{Title: "x"}
	h.set(func() { h.mergeChecks = []string{"failure"} })
	c.exportRound(b, p)
	waitEvent(t, b, `The task "Other" is repairing that branch already`)
	if m, _ := h.count(); m != 2 {
		t.Errorf("%d merges", m)
	}
	delete(c.tasks, other.ID)
}

func TestLeaveTheBaseToMe(t *testing.T) {
	c, p, h, tk, _ := baseFixture(t, repairAnswer)
	h.mergeChecks = []string{""}
	c.exportRound(tk, p)
	waitEventOnly(t, tk, "Pull request #1 is in dev")
	rec := pressFinish(c, tk, `{"on":false}`)
	waitWatchEnds(t, tk)
	if rec.Code != 200 || !hasEvent(tk, "no longer watches or repairs it") {
		t.Fatal(rec.Code, rec.Body, taskEvents(tk))
	}
	h.set(func() { h.checks[gitT(t, h.bare, "rev-parse", "dev")] = "failure" })
	time.Sleep(50 * time.Millisecond)
	if _, o := h.count(); o != 1 || tk.Round != 1 {
		t.Error("it went on")
	}
}

// A repair that a restart or a pause cuts off before it changed anything is taken back, and its watch goes on.
func TestRepairIsTakenBack(t *testing.T) {
	b := &baseWatch{Branch: "dev", Pull: 1, Head: "abc", Merge: "def", Reran: true}
	tk := &Task{ID: "t1", dir: t.TempDir(), Round: 2, BaseFixIn: 2, BaseFixes: 2, CIFixRun: 2, FixFor: "x", Status: "fixing", CIBack: &ciWatch{SHA: "def", Round: 1, Base: b}}
	w := tk.takeBackLocked()
	if w == nil || w.Base != b || tk.Round != 1 || tk.BaseFixes != 1 || tk.BaseFixIn != 1 || tk.MergedSHA != "abc" || tk.CIFixRun != 0 || tk.FixFor != "" || tk.Status != "done" {
		t.Fatalf("%+v %+v", w, tk)
	}
	// The note of a newer watch is not removed by the end of an older one.
	saveCIWatch(tk, *w)
	dropCIWatch(tk, "def")
	if _, err := os.Stat(ciWatchFile(tk)); err != nil {
		t.Error("removed by another watch")
	}
	dropCIWatch(tk, "base abc")
	if _, err := os.Stat(ciWatchFile(tk)); err == nil {
		t.Error("kept")
	}
}

func waitEventOnly(t *testing.T, tk *Task, what string) {
	t.Helper()
	eventually(t, what, func() bool { return hasEvent(tk, what) })
}

func pressFinish(c *Controller, tk *Task, body string) *httptest.ResponseRecorder {
	c.mu.Lock()
	c.sessions = map[sessKey]savedSession{sessionKey("here"): {time.Now().Add(time.Hour), sessionMeta{User: adminID}}}
	c.mu.Unlock()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/tasks/"+tk.ID+"/finish", strings.NewReader(body))
	r.SetPathValue("id", tk.ID)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "here"})
	c.handleTaskFinish(rec, r)
	return rec
}

// The checks of the merge were cancelled and a newer commit is red: that may be somebody else's, so the owner is asked
// first. A server that does not say what was red before is asked again, not taken for "nothing was".
func TestRedThatMayBeOthersWaits(t *testing.T) {
	c, p, h, tk, _ := baseFixture(t, repairAnswer)
	h.mergeChecks = []string{""}
	c.exportRound(tk, p)
	waitEventOnly(t, tk, "Pull request #1 is in dev")
	merged := gitT(t, h.bare, "rev-parse", "dev")
	commitTo(t, h.seed, "dev", "other.txt", "x\n")
	newer := gitT(t, h.bare, "rev-parse", "dev")
	h.set(func() { h.checks[newer], h.checks[merged] = "failure", "cancelled" })
	waitEvent(t, tk, "may be the work of others")
	if _, o := h.count(); o != 1 || tk.Round != 1 {
		t.Fatal("it repaired that")
	}
	h.set(func() { h.broken = gitT(t, h.bare, "rev-parse", merged+"^") })
	if rec := pressFinish(c, tk, `{"on":true}`); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	time.Sleep(100 * time.Millisecond)
	if tk.Round != 1 {
		t.Fatal("it repaired without knowing what was red before")
	}
	h.set(func() { h.broken = "" })
	waitEvent(t, tk, "The checks on dev passed after pull request #2")
}

func TestRepairInProgress(t *testing.T) {
	c := testController(t)
	p := testProjectIn(t, c, "proj_a", "Shed")
	o := &Task{ID: "t2", ProjectID: p.ID, Round: 2, BaseFixIn: 2, BaseFixes: 1}
	c.tasks["t2"] = o
	for status, want := range map[string]bool{"fixing": true, "interrupted": true, "done": false, "failed": false} {
		o.Status = status
		if got := c.repairs(p, nil) != nil; got != want {
			t.Errorf("%s: %v", status, got)
		}
	}
}
