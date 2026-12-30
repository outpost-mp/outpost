package main

// Planning a task: answers that are not a plan, questions, notes that arrive while the planner writes, large projects,
// mockups, tests first, and tasks nobody watches.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const goodPlan = `{"title":"Dice","summary":"Rolls.","language":"python","note":" short ","subtasks":[{"id":"s1","title":"Core","files":["dice.py"],"instructions":"write roll()"},` +
	`{"id":"s2","title":"CLI","files":["cli.py"],"depends_on":["s1"],"instructions":"write main()"}],"test_command":"python3 -m unittest"}`

type planRig struct {
	*bonRig
	specs []InferenceSpec
	sys   []string
	asks  []string
	hook  func(n int) // called while the planner writes answer n (from 0)
}

// newPlanRig is a task whose planner, a node, gives these answers in turn. "!" answers are cut off, "~" ones were a loop.
func newPlanRig(t *testing.T, answers ...string) *planRig {
	t.Helper()
	r := &planRig{bonRig: newBonRig(t, map[string]string{"n1": "coder-30b"})}
	c, tk := r.c, r.task
	c.tasks = map[string]*Task{"t1": tk}
	retireTasksAtCleanup(t, c)
	c.spendLedger() // the first look writes spend.json, and a plan's title makes that look in the background
	p := &Project{ID: "p1", Name: "Games", slot: make(chan struct{}, 1)}
	p.slot <- struct{}{} // another task works, so an approved plan waits
	c.projects = map[string]*Project{"p1": p}
	tk.Title, tk.Prompt, tk.Planner, tk.Status, tk.Round, tk.Plan, tk.Subtasks, tk.ProjectID = "", "a dice game", "node:n1", "planning", 1, nil, nil, "p1"
	if err := tk.makeDirs(); err != nil {
		t.Fatal(err)
	}
	tk.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: "a dice game"})
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		n := len(r.asks)
		r.specs, r.sys, r.asks = append(r.specs, spec), append(r.sys, spec.Messages[0].Content), append(r.asks, spec.Messages[len(spec.Messages)-1].Content)
		if r.hook != nil {
			r.hook(n)
		}
		out := &InferenceOutput{Text: answers[min(n, len(answers)-1)], FinishReason: "stop"}
		if s, ok := strings.CutPrefix(out.Text, "!"); ok {
			out.Text, out.FinishReason = s, "length"
		} else if s, ok := strings.CutPrefix(out.Text, "~"); ok {
			out.Text, out.FinishReason = s, repeatFinish
		} else if out.Text == "error" {
			return nil, errors.New("the model fell over")
		} else if out.Text == "crash" {
			return nil, errf("inference_unavailable", true, "the model server stopped")
		}
		return out, nil
	}
	return r
}

func (r *planRig) kinds() string {
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	var out []string
	for _, m := range r.task.Messages {
		out = append(out, m.Kind)
	}
	return r.task.Status + ": " + strings.Join(out, " ")
}

func TestAPlanWaitsForApproval(t *testing.T) {
	r := newPlanRig(t, "Here it is:\n```json\n"+goodPlan+"\n```")
	r.task.EstimateUSD = 3
	r.c.planTask(shortCtx(t), r.task)
	if got := r.kinds(); got != "awaiting_approval: text plan" {
		t.Fatalf("%s\n%s", got, r.logs())
	}
	tk := r.task
	if tk.Title != "Dice" || tk.EstimateUSD != 0 || tk.Approved != nil || len(tk.Subtasks) != 2 || tk.Subtasks[1].ID != "s2" || tk.Subtasks[1].Status != "pending" {
		t.Errorf("%+v", tk)
	}
	if m := tk.Messages[1]; m.Text != "short" || m.Plan == nil || m.Plan.Title != "Dice" {
		t.Errorf("%+v", m)
	}
	if !strings.Contains(r.asks[0], "User: a dice game") || strings.Contains(r.asks[0], "already asked") || strings.Contains(r.asks[0], "Nobody is watching") ||
		strings.Contains(r.asks[0], "could not be used") || strings.Contains(r.sys[0], "MOCKUP MODE") || strings.Contains(r.sys[0], "need_files") || r.specs[0].Params.JSONSchema != nil {
		t.Errorf("asked %s", r.asks[0])
	}
}

func TestATitleThePersonGaveStays(t *testing.T) {
	r := newPlanRig(t, goodPlan)
	r.task.Title = "My game"
	r.c.planTask(shortCtx(t), r.task)
	if r.task.Title != "My game" {
		t.Error(r.task.Title)
	}
}

// An answer that is no plan is asked for again with the reason, and the second time held to the shape of a plan.
func TestAnAnswerThatIsNoPlan(t *testing.T) {
	for first, why := range map[string]string{
		"Sure! I will write a game.": "not valid JSON",
		" ":                          "the answer was empty",
		"!" + goodPlan[:80]:          "reached the length limit",
		"~" + goodPlan[:80]:          "kept repeating the same lines",
		`{"title":"x","subtasks":[{"id":"s1","title":"a","files":[]}]}`: "lists no files",
		`{"title":"x"}`: "has no subtasks",
		`{"questions":[{"question":" ","options":[]}]}`: "no usable options",
	} {
		r := newPlanRig(t, first, goodPlan)
		r.c.planTask(shortCtx(t), r.task)
		if r.kinds() != "awaiting_approval: text plan" || len(r.asks) != 2 {
			t.Errorf("%q: %s after %d calls\n%s", first, r.kinds(), len(r.asks), r.logs())
			continue
		}
		if !strings.Contains(r.asks[1], "could not be used") || !strings.Contains(r.asks[1], why) || !strings.Contains(r.asks[1], "a dice game") {
			t.Errorf("%q: asked again with %q", first, r.asks[1])
		}
		if r.specs[1].Params.JSONSchema == nil {
			t.Errorf("%q: the second answer is not held to a shape", first)
		}
		if hot := *r.specs[1].Params.Temperature > 0.3; hot != strings.HasPrefix(first, "~") {
			t.Errorf("%q: temperature %v", first, *r.specs[1].Params.Temperature)
		}
	}
}

func TestAPlannerThatNeverMakesAPlan(t *testing.T) {
	r := newPlanRig(t, "no")
	r.c.planTask(shortCtx(t), r.task)
	if tk := r.task; r.kinds() != "awaiting_approval: text plan" || len(r.asks) != 3 || !tk.Plan.Fallback || len(tk.Subtasks) != 1 ||
		tk.Title != "a dice game" || !strings.Contains(tk.Plan.Note, "single agent task") || !tk.Plan.Subtasks[0].Edits {
		t.Errorf("%s after %d calls: %+v", r.kinds(), len(r.asks), r.task.Plan)
	}
	r = newPlanRig(t, "no")
	r.c.settings.AgentOff = true
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "failed: text error" || !strings.Contains(r.task.Error, "did not produce a usable plan") || r.task.Plan != nil {
		t.Errorf("%s: %q", r.kinds(), r.task.Error)
	}
	r = newPlanRig(t, "error")
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "failed: text error" || !strings.Contains(r.task.Error, "the model fell over") || len(r.asks) != 1 {
		t.Errorf("%s after %d: %q", r.kinds(), len(r.asks), r.task.Error)
	}
}

// A planner's model server that crashed is waited for and asked again: the task has no other node to go to.
func TestAPlannerThatCrashesIsAskedAgain(t *testing.T) {
	r := newPlanRig(t, "crash", "no", goodPlan)
	r.c.planTask(shortCtx(t), r.task)
	// The crash does not use up a try for a wrong answer, and the request stays as it was.
	if r.kinds() != "awaiting_approval: text plan" || len(r.asks) != 3 || r.asks[1] != r.asks[0] || r.specs[1].Params.JSONSchema != nil || r.task.Plan.Fallback {
		t.Errorf("%s after %d calls\n%s", r.kinds(), len(r.asks), r.logs())
	}
	failed := func(calls int) {
		t.Helper()
		msgs := r.task.Messages
		if r.kinds() != "failed: text error" || len(r.asks) != calls || !strings.HasPrefix(r.task.Error, "the model server stopped") || msgs[len(msgs)-1].Text != "the model server stopped" {
			t.Errorf("%s after %d calls: %q %q", r.kinds(), len(r.asks), r.task.Error, msgs[len(msgs)-1].Text)
		}
	}
	r = newPlanRig(t, "crash")
	r.c.planTask(shortCtx(t), r.task)
	failed(1 + maxPlannerCrashes)
	// With no model loaded there is nothing to wait for.
	r = newPlanRig(t, "crash")
	r.hook = func(int) {
		r.c.mu.Lock()
		r.c.peekLiveLocked("n1").hb.LoadedModel = ""
		r.c.mu.Unlock()
	}
	r.c.planTask(shortCtx(t), r.task)
	failed(1)
	// Stop ends the wait.
	r = newPlanRig(t, "crash")
	ctx, cancel := context.WithCancel(shortCtx(t))
	defer cancel()
	r.hook = func(int) { time.AfterFunc(20*time.Millisecond, cancel) }
	r.c.planTask(ctx, r.task)
	if r.kinds() != "planning: text" || len(r.asks) != 1 {
		t.Errorf("%s after %d calls", r.kinds(), len(r.asks))
	}
}

// A task keeps its planner. When that node was removed from the cluster since, the node Auto would pick plans, and
// with no node ready the task fails at once with the reason, instead of waiting ten minutes for a node that cannot
// come back (found by testing/cluster_drill.py: a message to a finished task after its node was removed).
func TestAPlannerThatWasRemovedIsReplaced(t *testing.T) {
	r := newPlanRig(t, goodPlan)
	r.task.Planner = "node:gone"
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "awaiting_approval: text plan" || len(r.asks) != 1 || r.task.Planner != "node:n1" || !strings.Contains(r.logs(), "was removed from the cluster, so") {
		t.Errorf("%s after %d calls, planner %s\n%s", r.kinds(), len(r.asks), r.task.Planner, r.logs())
	}
	r = newPlanRig(t, goodPlan)
	r.task.Planner = "node:gone"
	r.c.mu.Lock()
	r.c.peekLiveLocked("n1").hb.LoadedModel = "" // nothing else can plan
	r.c.mu.Unlock()
	start := time.Now()
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "failed: text error" || len(r.asks) != 0 || !strings.Contains(r.task.Error, "was removed from the cluster") || r.task.Planner != "node:gone" || time.Since(start) > 2*time.Second {
		t.Errorf("%s after %d calls in %v: %q", r.kinds(), len(r.asks), time.Since(start), r.task.Error)
	}
}

// A planner's node that dropped out is waited for. When it is back and runs no model, with none on its way (somebody
// unloaded it), the wait ends there with the reason, not ten minutes later with "node is offline" (found by
// testing/cluster_drill.py: an unload beside a controller restart beside a task being planned).
func TestAPlannerThatComesBackWithoutAModelIsNotWaitedFor(t *testing.T) {
	r := newPlanRig(t, "crash")
	r.hook = func(int) {
		r.c.mu.Lock()
		r.c.liveLocked("n1").conn = nil // it dropped out
		r.c.mu.Unlock()
		time.AfterFunc(100*time.Millisecond, func() {
			r.c.mu.Lock()
			r.c.liveLocked("n1").conn = &nodeConn{since: time.Now().Add(-time.Hour)}
			r.c.liveLocked("n1").hb = &Heartbeat{recv: time.Now()}
			r.c.mu.Unlock()
		})
	}
	start := time.Now()
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "failed: text error" || len(r.asks) != 1 || !strings.Contains(r.task.Error, "has no model loaded: load one on the Nodes page") || time.Since(start) > 8*time.Second {
		t.Errorf("%s after %d calls in %v: %q\n%s", r.kinds(), len(r.asks), time.Since(start), r.task.Error, r.logs())
	}
}

// The same when the node is removed in the middle of a planning call: its job is lost, and the next call goes to
// another node at once instead of waiting for the one that is gone.
func TestAPlannerRemovedDuringACallIsReplaced(t *testing.T) {
	r := newPlanRig(t, "crash", goodPlan)
	r.c.mu.Lock()
	r.c.nodes["n2"] = &NodeRec{ID: "n2", Name: "two"}
	r.c.mu.Unlock()
	r.task.Planner = "node:n2"
	r.hook = func(n int) {
		if n == 0 {
			r.c.mu.Lock()
			delete(r.c.nodes, "n2")
			r.c.mu.Unlock()
		}
	}
	start := time.Now()
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "awaiting_approval: text plan" || len(r.asks) != 2 || r.task.Planner != "node:n1" || time.Since(start) > 3*time.Second {
		t.Errorf("%s after %d calls in %v, planner %s\n%s", r.kinds(), len(r.asks), time.Since(start), r.task.Planner, r.logs())
	}
}

func TestStopWhilePlanning(t *testing.T) {
	for _, answer := range []string{goodPlan, "error", `{"questions":[{"question":"Colour?","options":["red","blue"]}]}`} {
		r := newPlanRig(t, answer)
		ctx, cancel := context.WithCancel(shortCtx(t))
		r.hook = func(int) { cancel() }
		r.c.planTask(ctx, r.task)
		if r.kinds() != "planning: text" || r.task.Plan != nil || r.task.Asked {
			t.Errorf("%.20s: %s", answer, r.kinds())
		}
	}
}

func TestThePlannerAsksOnce(t *testing.T) {
	ask := `{"note":" two things ","questions":[{"question":"Colour?","options":["red","blue"],"recommended":["Red"]},{"question":"Size?","options":["small","big"]}]}`
	r := newPlanRig(t, ask, ask, goodPlan)
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "awaiting_answers: text questions" || !r.task.Asked || len(r.asks) != 1 {
		t.Fatalf("%s\n%s", r.kinds(), r.logs())
	}
	if m := r.task.Messages[1]; m.Text != "two things" || len(m.Questions) != 2 || !slices.Equal(m.Questions[0].Recommended, []string{"red"}) {
		t.Errorf("%+v", m)
	}
	r.task.addMsg(TaskMessage{Role: "user", Kind: "answers", Text: "Colour? → green"})
	r.c.planTask(shortCtx(t), r.task) // asks again, is told off, then plans
	if r.kinds() != "awaiting_approval: text questions answers plan" || len(r.asks) != 3 {
		t.Fatalf("%s after %d", r.kinds(), len(r.asks))
	}
	for _, w := range []string{"You asked:\n  - Colour? (options: red / blue)\n", "User: Colour? → green", "You have already asked your questions"} {
		if !strings.Contains(r.asks[1], w) {
			t.Errorf("not told %q:\n%s", w, r.asks[1])
		}
	}
	if !strings.Contains(r.asks[2], "you asked questions again") {
		t.Errorf("%s", r.asks[2])
	}
}

// A note sent while the planner writes is given to it with its answer so far, and never counts as a failed try.
func TestANoteWhileThePlannerWrites(t *testing.T) {
	r := newPlanRig(t, "no", "no", goodPlan, goodPlan)
	r.hook = func(n int) {
		if n == 2 {
			r.task.mu.Lock()
			r.task.Queued = append(r.task.Queued, QueuedNote{ID: "q1", Text: "with two dice"})
			r.task.mu.Unlock()
		}
	}
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "awaiting_approval: text text plan" || len(r.asks) != 4 || r.task.Plan.Fallback || len(r.task.Queued) != 0 {
		t.Fatalf("%s after %d calls\n%s", r.kinds(), len(r.asks), r.logs())
	}
	if a := r.asks[3]; !strings.Contains(a, "Your answer to the request above") || !strings.Contains(a, `"title":"Dice"`) || !strings.Contains(a, "User: with two dice") {
		t.Errorf("%s", a)
	}
	// One that was waiting before is simply part of the request.
	r = newPlanRig(t, goodPlan)
	r.task.Queued = []QueuedNote{{ID: "q1", Text: "with three dice"}}
	r.c.planTask(shortCtx(t), r.task)
	if len(r.asks) != 1 || !strings.Contains(r.asks[0], "User: with three dice") || r.kinds() != "awaiting_approval: text text plan" {
		t.Errorf("%s: %s", r.kinds(), r.asks[0])
	}
}

// The planner of a large project sees an index and may ask for files a few times. What it saw stays as it was, so that a
// cache can be used, and an answer that is of no use says why in the log.
func TestPlanningOnALargeProject(t *testing.T) {
	r := newPlanRig(t, `{"need_files":["pkg/a.py"]}`, `{"need_files":["pkg/b.py","pkg/a.py"]}`, `{"need_files":["pkg/", "no/such.py"]}`, `{"need_files":["pkg/c.py"]}`, goodPlan)
	for _, f := range []string{"a", "b", "c", "d"} {
		writeAt(t, filepath.Join(r.task.repoDir(), "pkg", f+".py"), "def func_"+f+"():\n    pass  # inside "+f+"\n"+strings.Repeat("# padding line\n", 400))
	}
	r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: 16000} // room for some of the files, not for all four
	r.task.Round = 2
	r.task.Messages[0].Text = "the first request"
	r.task.Messages = append(r.task.Messages, TaskMessage{ID: "m2", Role: "user", Kind: "text", Text: "now with teams", Round: 2})
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "awaiting_approval: text text plan" || len(r.asks) != 5 {
		t.Fatalf("%s after %d\n%s", r.kinds(), len(r.asks), r.logs())
	}
	if !strings.Contains(r.sys[0], "need_files") || !strings.Contains(r.asks[0], "Project index") || !strings.Contains(r.asks[0], "func_a") || strings.Contains(r.asks[0], "inside a") {
		t.Errorf("%s", r.asks[0])
	}
	for _, w := range []string{"Files you asked for:", "inside a", "User: now with teams", "Earlier requests and answers, oldest first:\n- the first request\n\n"} {
		if !strings.Contains(r.asks[1], w) {
			t.Errorf("not shown %q", w)
		}
	}
	for i := 1; i < 4; i++ {
		if !strings.HasPrefix(r.asks[i], r.asks[i-1]) {
			t.Errorf("prompt %d does not go on from the one before", i)
		}
	}
	if !strings.Contains(r.asks[2], "inside b") || strings.Count(r.asks[2], "inside a") != 1 || !strings.Contains(r.asks[2], "Already shown above: pkg/a.py.") || !strings.Contains(r.asks[2], "at most 1 time more)") {
		t.Errorf("the second request: %s", r.asks[2][len(r.asks[1]):])
	}
	if !strings.Contains(r.asks[3], "pkg/ index") || !strings.Contains(r.asks[3], "Not in the project: no/such.py.") || !strings.Contains(r.asks[3], "You cannot ask for more files") {
		t.Errorf("the third request: %s", r.asks[3][len(r.asks[2]):])
	}
	if strings.Contains(r.asks[4], "inside c") || !strings.Contains(r.asks[4], "could not be used: you asked for files again after 3 times") {
		t.Error("files were given a fourth time")
	}
	if !strings.Contains(r.logs(), "Asking the planner again (try 2 of 3): its answer could not be used: you asked for files again") {
		t.Error("the log does not say why:", r.logs())
	}
}

func TestPlanningAFollowUpOnASmallProject(t *testing.T) {
	r := newPlanRig(t, goodPlan)
	writeAt(t, filepath.Join(r.task.repoDir(), "old.py"), "# the old code\n")
	r.task.Seeded = true
	p := r.c.plannerPrompt(r.task, 50000)
	if !strings.Contains(p, "This request starts from existing files") || !strings.Contains(p, "# the old code") || strings.Contains(p, "test command is") {
		t.Errorf("%s", p)
	}
	r.c.projects["p1"].TestCommand = "make test"
	if p = r.c.plannerPrompt(r.task, 50000); !strings.Contains(p, "The project's test command is: make test") {
		t.Errorf("%s", p)
	}
	r.task.Messages = append(r.task.Messages, TaskMessage{Kind: "plan", Role: "assistant", Round: 1, Plan: &Plan{Title: "First", Summary: "It was.", TestCommand: "old test"}},
		TaskMessage{Role: "user", Kind: "steer", Text: "a steer", Round: 1}, TaskMessage{Role: "user", Kind: "text", Text: "dropped", Round: 1, Superseded: true},
		TaskMessage{Role: "user", Kind: "text", Text: "the second", Round: 2, Images: []string{"a.png"}},
		TaskMessage{Kind: "plan", Role: "assistant", Round: 2, Plan: &Plan{Title: "Second"}}, TaskMessage{Role: "user", Kind: "text", Text: "smaller please", Round: 2})
	r.task.Round = 2
	p = r.c.plannerPrompt(r.task, 50000)
	for _, w := range []string{"This is a follow-up request", "Project: First\nIt was.\n", "Test command so far: old test", "- a dice game\n", "Current project files:\n", "# the old code",
		"User: the second\n(The user attached 1 image(s)", "You proposed a plan (below).", "Your latest plan:\n{\n  \"title\": \"Second\"", "User: smaller please"} {
		if !strings.Contains(p, w) {
			t.Errorf("no %q in\n%s", w, p)
		}
	}
	for _, w := range []string{"a steer", "dropped", "User: a dice game", "starts from existing files"} {
		if strings.Contains(p, w) {
			t.Errorf("%q should not be there", w)
		}
	}
}

func TestAMockupPlan(t *testing.T) {
	mock := `{"title":"Looks","setup_command":"x","test_command":"y","subtasks":[{"id":"a","title":"A","files":["mockups/a.html"],"instructions":"x"},{"id":"b","title":"B","files":["mockups/b.html"],"instructions":"y"}]}`
	r := newPlanRig(t, goodPlan, mock)
	r.task.Mockup, r.task.TestFirst = true, true
	r.c.planTask(shortCtx(t), r.task)
	if p := r.task.Plan; p == nil || !p.Mockup || p.TestCommand != "" || p.SetupCommand != "" || len(r.asks) != 2 || !strings.Contains(r.sys[0], "MOCKUP MODE") || !strings.Contains(r.asks[1], "mockups/<name>.html") {
		t.Errorf("%+v after %d calls\n%s", p, len(r.asks), r.logs())
	}
	// Designs have no one-agent way out.
	r = newPlanRig(t, "no")
	r.task.Mockup = true
	if r.c.planTask(shortCtx(t), r.task); r.kinds() != "failed: text error" {
		t.Error(r.kinds())
	}
}

func TestTestsFirst(t *testing.T) {
	with := strings.Replace(goodPlan, `"subtasks":[`, `"subtasks":[{"id":"s0","title":"Tests","files":["test_dice.py"],"instructions":"test it"},`, 1)
	r := newPlanRig(t, goodPlan, with)
	r.task.TestFirst = true
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "awaiting_approval: text plan" || len(r.asks) != 2 || !strings.Contains(r.asks[1], "writes only the test files") || !strings.Contains(r.asks[0], strings.TrimSpace(testFirstRules)) {
		t.Fatalf("%s after %d", r.kinds(), len(r.asks))
	}
	for _, s := range r.task.Plan.Subtasks[1:] {
		if !slices.Contains(s.DependsOn, "s0") {
			t.Errorf("%s does not wait for the tests", s.ID)
		}
	}
	// Only a new project's first request starts with its tests.
	r = newPlanRig(t, goodPlan)
	r.task.TestFirst, r.task.Seeded = true, true
	if r.c.planTask(shortCtx(t), r.task); len(r.asks) != 1 || strings.Contains(r.asks[0], strings.TrimSpace(testFirstRules)) {
		t.Error("asked for on a project with files")
	}
}

// Which plans start without a click.
func TestPlansThatStartOnTheirOwn(t *testing.T) {
	for name, x := range map[string]struct {
		set  func(*Task)
		runs bool
		says string
	}{
		"a schedule":                 {func(t *Task) { t.Unattended = true }, true, "started by a schedule"},
		"a schedule, second request": {func(t *Task) { t.Unattended, t.Round = true, 2 }, false, ""},
		"a schedule, link answered":  {func(t *Task) { t.Unattended, t.LinkAnswered = true, true }, false, ""},
		"the project chat":           {func(t *Task) { t.FromChat = true }, true, "the project conversation asked"},
		"held":                       {func(t *Task) { t.FromChat, t.HoldReason = true, "a web page was read" }, false, "Waiting for you: a web page was read."},
		"a plan was shown already":   {func(t *Task) { t.FromChat = true; t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan"}) }, false, ""},
		"a later request":            {func(t *Task) { t.FromChat, t.Round = true, 2 }, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPlanRig(t, goodPlan)
			x.set(r.task)
			r.c.planTask(shortCtx(t), r.task)
			deadline := time.Now().Add(testPatience)
			for r.task.statusNow() == "running" && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			r.task.mu.Lock()
			defer r.task.mu.Unlock()
			if (r.task.Approved != nil) != x.runs || (r.task.Status == "queued") != x.runs || !x.runs && r.task.Status != "awaiting_approval" {
				t.Errorf("%s, approved %v", r.task.Status, r.task.Approved)
			}
			said := false
			for _, m := range r.task.Messages {
				said = said || m.Kind == "event" && x.says != "" && strings.Contains(m.Text, x.says)
			}
			if said != (x.says != "") {
				t.Errorf("%+v", r.task.Messages)
			}
			if un := strings.Contains(r.asks[0], "Nobody is watching this task"); un != r.task.Unattended {
				t.Errorf("told so: %v", un)
			}
		})
	}
}

func (t *Task) statusNow() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Status
}

func TestPlansThatAreRefused(t *testing.T) {
	many := func(n int) []PlanSubtask {
		var out []PlanSubtask
		for i := range n {
			out = append(out, PlanSubtask{ID: string(rune('a' + i)), Files: []string{string(rune('a'+i)) + ".py"}})
		}
		return out
	}
	ok := func(p *Plan) bool { return validatePlan(p) == nil }
	if !ok(&Plan{Subtasks: many(maxSubtasks)}) || ok(&Plan{Subtasks: many(maxSubtasks + 1)}) {
		t.Error("the limit is off")
	}
	for name, s := range map[string][]PlanSubtask{
		"no id":           {{ID: " ", Files: []string{"a"}}},
		"the same id":     {{ID: "a", Files: []string{"a"}}, {ID: " a ", Files: []string{"b"}}},
		"an empty path":   {{ID: "a", Files: []string{" ./ "}}},
		"a path outside":  {{ID: "a", Files: []string{"/etc/passwd/../../x"}}, {ID: "b", Files: []string{"../x"}}},
		"a hidden double": {{ID: "a", Files: []string{"x.py"}}, {ID: "b", Files: []string{" ./x.py"}}},
	} {
		if ok(&Plan{Subtasks: s}) {
			t.Errorf("%s passed", name)
		}
	}
	p := &Plan{Subtasks: []PlanSubtask{{ID: " a ", Files: []string{" ./x.py ", "x.py"}, Kind: " Investigate ", Difficulty: "HARD"}}, Artifacts: []string{" ./dist/* "}}
	if err := validatePlan(p); err != nil || p.Subtasks[0].ID != "a" || p.Subtasks[0].Files[0] != "x.py" || p.Subtasks[0].Kind != "investigate" || p.Subtasks[0].Difficulty != "hard" || p.Artifacts[0] != "dist/*" {
		t.Errorf("%v %+v", err, p)
	}
	for _, n := range []int{20, 21} {
		p.Artifacts = slices.Repeat([]string{"dist/x"}, n)
		if ok(p) != (n == 20) {
			t.Errorf("%d artifact patterns", n)
		}
	}
	if p.Artifacts = []string{"../out"}; ok(p) {
		t.Error("an artifact outside passed")
	}
}

func TestJoiningSubtasks(t *testing.T) {
	p := &Plan{Subtasks: []PlanSubtask{
		{ID: "a", Title: "One", Files: []string{"x.py"}, Instructions: "do x", Difficulty: "easy", Kind: "investigate"},
		{ID: "b", Title: "Two", Files: []string{"./x.py", "y.py"}, Instructions: "do y", Difficulty: "hard", DependsOn: []string{"a", "d"}},
		{ID: "c", Files: []string{"z.py"}, DependsOn: []string{"a", "b"}}, {ID: "d", Files: []string{"q.py"}}}}
	mergeSharedFiles(p)
	if len(p.Subtasks) != 3 {
		t.Fatalf("%+v", p.Subtasks)
	}
	a, c := p.Subtasks[0], p.Subtasks[1]
	if a.Title != "One + Two" || !slices.Equal(a.Files, []string{"x.py", "y.py"}) || a.Instructions != "do x\n\ndo y" || a.Difficulty != "hard" || a.Kind != "" || !slices.Equal(a.DependsOn, []string{"d"}) {
		t.Errorf("%+v", a)
	}
	if !slices.Equal(c.DependsOn, []string{"a"}) {
		t.Errorf("%+v", c)
	}
}

// taskCall sends body to a handler of the rig's task.
func (r *planRig) taskCall(t *testing.T, h http.HandlerFunc, body string, vals ...string) {
	t.Helper()
	if code, msg := askTask(h, "t1", "", body, vals...); code != 200 {
		t.Fatal(code, msg)
	}
	r.task.mu.Lock()
	done := r.task.done
	r.task.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (r *planRig) bigProject(t *testing.T) {
	t.Helper()
	r.task.Seeded = true
	for i := range 30 {
		writeAt(t, filepath.Join(r.task.repoDir(), fmt.Sprintf("m%d.py", i)), "def f():\n"+strings.Repeat("    x = 1\n", 400))
	}
}

// The answer to the planner's request for files still has the linked page and the project's memory.
func TestPlannerKeepsLinksAndMemoryWhenItAsksForFiles(t *testing.T) {
	r := newPlanRig(t, `{"need_files":["m1.py"]}`, goodPlan)
	r.bigProject(t)
	if _, code, err := r.c.addMemory("", "Uses Go 1.26.", "", "test"); err != nil {
		t.Fatal(code, err)
	}
	r.task.Messages[0].Text = "follow the spec at https://docs.example.com/need-files"
	webCacheMu.Lock()
	storeWebCacheLocked("false|https://docs.example.com/need-files", webEntry{text: "THE-SPEC-TEXT", at: time.Now()})
	webCacheMu.Unlock()
	r.c.planTask(shortCtx(t), r.task)
	if len(r.asks) != 2 || !strings.Contains(r.asks[1], "Files you asked for") {
		t.Fatal(len(r.asks), r.logs())
	}
	for i, a := range r.asks {
		if strings.Count(a, "THE-SPEC-TEXT") != 1 || strings.Count(a, "Uses Go 1.26.") != 1 {
			t.Errorf("prompt %d lost the linked page or the memory, or has it twice", i)
		}
	}
}

// A change to a waiting plan fails: Try again asks the planner again instead of offering the old plan.
func TestTryAgainAfterAFailedChangeToThePlan(t *testing.T) {
	r := newPlanRig(t, goodPlan, "error", goodPlan)
	r.c.planTask(shortCtx(t), r.task)
	r.taskCall(t, r.c.handleTaskMessage, `{"text":"write it in Go instead"}`)
	if r.task.Status != "failed" {
		t.Fatal(r.kinds())
	}
	r.taskCall(t, r.c.handleResumeTask, `{}`)
	if len(r.asks) != 3 || !strings.Contains(r.asks[2], "write it in Go instead") || r.task.Status != "awaiting_approval" {
		t.Errorf("%d calls, %s", len(r.asks), r.kinds())
	}
	// Answered now: a later failure with nothing new asked offers the plan that is there.
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	if got := r.task.resumeFromLocked("failed", ""); got != "awaiting_approval" {
		t.Error(got)
	}
}

// Files edited by hand after a failed request: Try again plans the request, with its pictures, not the edits.
func TestTryAgainAfterEditsByHandPlansTheRequest(t *testing.T) {
	r := newPlanRig(t, "error", goodPlan)
	<-r.c.projects["p1"].slot // nobody else works in the project
	writeAt(t, filepath.Join(r.task.repoDir(), "old.py"), "x = 1\n")
	r.task.Status = "done"
	r.taskCall(t, r.c.handleTaskMessage, `{"text":"add a leaderboard"}`)
	if r.task.Status != "failed" {
		t.Fatal(r.kinds())
	}
	for i := range r.task.Messages {
		if r.task.Messages[i].Text == "add a leaderboard" {
			r.task.Messages[i].Images = []string{"board.png"}
		}
	}
	r.taskCall(t, r.c.handleSaveTaskFile, `{"path":"old.py","content":"x = 2\n"}`)
	r.taskCall(t, r.c.handleResumeTask, `{}`)
	_, conv, _ := strings.Cut(r.asks[len(r.asks)-1], "Conversation about this request:")
	if !strings.Contains(conv, "User: add a leaderboard") || !strings.Contains(conv, "attached 1 image") || roundRequestText(r.task) != "add a leaderboard" {
		t.Errorf("the request being planned is: %.200q", conv)
	}
	if r.task.Round != 4 || !slices.Contains(r.task.roundNumbers(), 3) {
		t.Errorf("round %d, kept %v: the edits keep a round of their own", r.task.Round, r.task.roundNumbers())
	}
}

// An edited opening request is a first request again: tests first, and the project's own test command.
func TestEditedOpeningRequestIsPlannedAsTheFirst(t *testing.T) {
	for _, seeded := range []bool{false, true} {
		r := newPlanRig(t, goodPlan)
		<-r.c.projects["p1"].slot
		tk := r.task
		r.c.projects["p1"].TestCommand = "make check-all"
		tk.Messages[0].ID = "m1"
		tk.TestFirst, tk.Seeded, tk.Status = !seeded, seeded, "cancelled"
		want := testFirstRules
		if seeded {
			want = "make check-all"
			writeAt(t, filepath.Join(tk.repoDir(), "old.py"), "x = 1\n")
		}
		if !strings.Contains(r.c.plannerPrompt(tk, 100000), want) {
			t.Fatal("setup")
		}
		r.taskCall(t, r.c.handleEditMessage, `{"text":"a dice game with cards"}`, "msg", "m1")
		if tk.Round != 2 || !strings.Contains(r.asks[0], want) {
			t.Errorf("seeded %v, round %d: the planner is not told %.40q", seeded, tk.Round, want)
		}
		if !seeded && len(r.asks) < 2 {
			t.Error("a plan without tests first was accepted")
		}
		// A real follow-up is not one.
		tk.mu.Lock()
		tk.Round = 3
		first := tk.firstRequestLocked()
		tk.mu.Unlock()
		if first {
			t.Error("a follow-up counts as the first request")
		}
	}
}

// Paused at the cap while planning, then given to a node: the prompt is made again, at the node's size.
func TestPlanningGivenToANodeAtTheCapFitsTheNode(t *testing.T) {
	r := newPlanRig(t, goodPlan)
	r.bigProject(t)
	r.c.nodes["n1"].LoadPrefs = nil
	want := r.c.plannerBudget(r.task)
	r.task.Planner = "claude"
	if big := len(r.c.plannerPrompt(r.task, r.c.plannerBudget(r.task))); big <= want {
		t.Fatalf("setup: %d bytes for Claude, %d fit the node", big, want)
	}
	r.task.CapUSD, r.task.ClaudeModel, r.task.resume = 0.0001, defaultClaudeModel, make(chan struct{}, 1)
	done := make(chan struct{})
	go func() { r.c.planTask(shortCtx(t), r.task); close(done) }()
	waitFor(t, func() bool {
		r.task.mu.Lock()
		defer r.task.mu.Unlock()
		return r.task.Status == "paused_cap"
	})
	if code, msg := askTask(r.c.handleResumeTask, "t1", "", `{"planner":"node:n1"}`); code != 200 {
		t.Fatal(code, msg)
	}
	<-done
	if len(r.asks) == 0 || len(r.asks[0]) > want || r.task.Status != "awaiting_approval" {
		t.Errorf("%d calls, %s, the node can take %d bytes", len(r.asks), r.kinds(), want)
	}
	if len(r.asks) > 0 {
		t.Logf("sent %d bytes", len(r.asks[0]))
	}
}
