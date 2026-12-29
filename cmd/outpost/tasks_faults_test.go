package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A file the single-request fixer was not shown is not replaced by what it made up.
func TestAFixDoesNotOverwriteAFileItWasNotShown(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "FAIL"}},
		[]string{"<<<FILE big.py>>>\nx = 1\n<<<END>>>\n<<<FILE ./dice.py>>>\nroll = 2\n<<<END>>>\n<<<FILE new.py>>>\ny = 1\n<<<END>>>"})
	big := strings.Repeat("# a long line of the real program\n", r.c.plannerBudget(r.task)/30+10)
	writeAt(t, filepath.Join(r.task.repoDir(), "big.py"), big)
	changed, err := r.c.fixOnce(shortCtx(t), r.task, r.task.Plan, "python3 -m unittest", "FAIL", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := textAt(filepath.Join(r.task.repoDir(), "big.py")); got != big {
		t.Errorf("big.py was replaced by %q", clipText(got, 100))
	}
	if strings.Join(changed, ",") != "dice.py,new.py" {
		t.Errorf("changed %v", changed)
	}
}

// Undoing the round a plan ran in takes its files away, so its subtasks are to be done again.
func TestUndoingAPlansRoundLeavesItsSubtasksToDo(t *testing.T) {
	c, tk := roundsTask(t)
	now := time.Now()
	tk.Plan, tk.Approved = &Plan{Subtasks: []PlanSubtask{{ID: "s1"}, {ID: "s2"}}}, &now
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Round: 2, Plan: tk.Plan})
	tk.Subtasks = []*SubtaskState{{ID: "s1", Status: "done", Attempts: 1}, {ID: "s2", Status: "failed", Error: "x"}}
	if w := askRound(c, c.handleUndoRound, "t1", "round=2"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, s := range tk.Subtasks {
		if s.Status != "pending" || s.Error != "" || s.Attempts != 0 {
			t.Errorf("%+v", *s)
		}
	}
}

// Undoing a change made by hand on top of the plan's round leaves the plan's work, and its subtasks, as they are.
func TestUndoingAHandEditKeepsTheSubtasks(t *testing.T) {
	c, tk := roundsTask(t)
	now := time.Now()
	tk.Plan, tk.Approved = &Plan{Subtasks: []PlanSubtask{{ID: "s1"}}}, &now
	tk.Subtasks = []*SubtaskState{{ID: "s1", Status: "done"}}
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Round: 2, Plan: tk.Plan})
	tk.Round = 3
	tk.addMsgLocked(TaskMessage{Role: "user", Kind: "hand_edit", Round: 3})
	if err := tk.writeFile("a.txt", "mine\n"); err != nil {
		t.Fatal(err)
	}
	if w := askRound(c, c.handleUndoRound, "t1", "round=3"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if s := tk.Subtasks[0]; s.Status != "done" {
		t.Errorf("%+v", *s)
	}
}

// In a round that never finished, a file that only exists is no sign that its subtask was done.
func TestPlanAsOfOfAnUnfinishedRound(t *testing.T) {
	_, tk := roundsTask(t) // round 1 wrote a.txt
	writeAt(t, filepath.Join(tk.repoDir(), "old.txt"), "there before the task\n")
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Round: 1, Plan: &Plan{Subtasks: []PlanSubtask{
		{ID: "wrote", Files: []string{"./a.txt"}},
		{ID: "failed", Files: []string{"old.txt"}},
		{ID: "looks", Kind: "investigate"},
	}}})
	status := func() (out []string) {
		_, subs, _ := tk.planAsOf(1)
		for _, s := range subs {
			out = append(out, s.ID+"="+s.Status)
		}
		return
	}
	if got := strings.Join(status(), " "); got != "wrote=done failed=pending looks=pending" {
		t.Errorf("unfinished: %s", got)
	}
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "result", Round: 1})
	if got := strings.Join(status(), " "); got != "wrote=done failed=done looks=done" {
		t.Errorf("finished: %s", got)
	}
}

// Nodes that stop during the tests are counted for each run of the tests, not over the whole task, and tests that
// failed are not called skipped because a later run could not be started.
func TestTestRunsThatBreakOff(t *testing.T) {
	lost, broken := errors.New("node is offline"), errors.New("no space left on device")
	fail := &ExecOutput{ExitCode: 1, StdoutTail: "FAIL"}
	type run struct {
		out *ExecOutput
		err error
	}
	for name, x := range map[string]struct {
		runs  []run
		tests string
	}{
		"a node stops before and after a fix": {[]run{{err: lost}, {err: lost}, {out: fail}, {err: lost}, {out: &ExecOutput{}}}, "passed"},
		"the tests cannot be started again":   {[]run{{out: fail}, {err: broken}}, "failing"},
		"the tests never start":               {[]run{{err: broken}}, "skipped"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newFixRig(t, nil, []string{"<<<FILE dice.py>>>\nroll = 2\n<<<END>>>"})
			n := 0
			r.c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) {
				got := x.runs[min(n, len(x.runs)-1)]
				n++
				return got.out, got.err
			}
			r.c.testAndFix(shortCtx(t), r.task)
			if s, tests, _ := r.state(); s != "done" || tests != x.tests {
				t.Errorf("%s, tests %s after %d runs, want %s\n%s", s, tests, n, x.tests, r.logs())
			}
		})
	}
}

// Time spent paused at a spending cap is not the agent's working time.
func TestWaitingAtACapIsNotTheAgentsTime(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	c.settings = defaultSettings()
	tk := agentTask(t, map[string]string{"a.py": "a\n"})
	tk.CostUSD, tk.CapUSD, tk.Status = 1, 1, "running"
	tk.resume = make(chan struct{})
	a := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolListFiles})
	a.limit = 100 * time.Millisecond
	n := 0
	a.step = func(ctx context.Context, _ llmRequest) (*llmResponse, error) {
		if n++; n > 1 {
			return &llmResponse{Text: "done"}, nil
		}
		go func() {
			time.Sleep(300 * time.Millisecond)
			tk.mu.Lock()
			ch := tk.resume
			tk.resume = make(chan struct{})
			tk.mu.Unlock()
			close(ch)
		}()
		if err := c.pauseForCap(ctx, tk, 0.1, ""); err != nil {
			return nil, err
		}
		return &llmResponse{Calls: []toolCall{call("1", "list_files", "{}")}}, nil
	}
	if err := a.loop(shortCtx(t)); err != nil {
		t.Fatal(err)
	}
	if a.Stopped != "" {
		t.Errorf("stopped: %s", a.Stopped)
	}
}

// A line that was cut in the middle is read again from its start.
func TestAHalfShownLineIsNotCountedAsShown(t *testing.T) {
	out, kept, total, cut := clipLines("one\ntwo\n"+strings.Repeat("x", 100)+"\nfour", 40)
	if !cut || kept != 2 || total != 4 {
		t.Errorf("kept %d of %d (%v): %q", kept, total, cut, out)
	}
	if _, kept, _, _ := clipLines(strings.Repeat("x", 100)+"\ntwo", 40); kept != 1 {
		t.Errorf("one long line: kept %d", kept)
	}
	repo := t.TempDir()
	writeAt(t, filepath.Join(repo, "a.txt"), "one\ntwo\n"+strings.Repeat("x", 100)+"\n")
	if got := readFileText(repo, "a.txt", 0, 0, 40); !strings.Contains(got, "start_line=3") {
		t.Errorf("%s", got)
	}
}

// What old write calls sent is dropped with old output, or a long run outgrows the model's window for good.
func TestCompactingDropsOldWrites(t *testing.T) {
	big := strings.Repeat("y", 5000)
	msgs := []agentMsg{{Role: "user", Text: "task"}}
	for _, name := range []string{"write_file", "edit_file", "append_file", "write_file", "write_file"} {
		args, _ := json.Marshal(map[string]string{"path": "a.py", "content": big})
		msgs = append(msgs, agentMsg{Role: "assistant", Calls: []toolCall{call("c", name, string(args))}}, agentMsg{Role: "tool", CallID: "c", Text: "wrote a.py"})
	}
	newest := msgs[len(msgs)-2].Calls[0].Args
	if !compactMsgs(msgs, 12000) {
		t.Fatal("nothing was dropped")
	}
	old := msgs[1].Calls[0].Args
	var m map[string]any
	if err := json.Unmarshal([]byte(old), &m); err != nil || m["path"] != "a.py" || len(old) > 300 {
		t.Errorf("oldest call: %v %s", err, clipText(old, 300))
	}
	if msgs[len(msgs)-2].Calls[0].Args != newest {
		t.Error("the newest call was cut")
	}
	// A model that copies the shortened call does not empty the file.
	tk := agentTask(t, map[string]string{"a.py": "keep\n"})
	a := &agentRun{t: tk, c: &Controller{}}
	got := a.execute(context.Background(), call("z", "write_file", old))
	if b, _ := os.ReadFile(filepath.Join(tk.repoDir(), "a.py")); string(b) != "keep\n" || !strings.HasPrefix(got, "error:") {
		t.Errorf("%q, file %q", got, b)
	}
}
