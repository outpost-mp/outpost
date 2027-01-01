package main

// The time limits and the stall mark of test runs, on the commands that really go to a node.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// sentRun is a command as it reached the node, and what the task looked like to the stall check meanwhile.
type sentRun struct {
	cmd     string
	limit   time.Duration
	stalled bool // it would be marked after 20 silent minutes
}

// runsOnNode has the rig's commands sent to a node that answers each with answer.
func (r *fixRig) runsOnNode(t *testing.T, answer func(cmd string) *JobResult) *[]sentRun {
	t.Helper()
	r.c.execStub = nil
	r.c.jobs = map[string]*JobRec{}
	r.c.tasks = map[string]*Task{"t1": r.task}
	r.c.nodes["n1"].Hello.Models = nil
	g := playNode(t, r.c, "n1")
	sent := &[]sentRun{}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer["job.dispatch"] = func(b json.RawMessage) {
		var job JobDispatch
		var es ExecSpec
		if json.Unmarshal(b, &job) != nil || json.Unmarshal(job.Spec, &es) != nil {
			t.Error("not a command")
		}
		cmd := strings.Join(es.Argv, " ")
		r.task.mu.Lock()
		silent := !r.task.quietRuns.runningLocked(time.Now().Add(20 * time.Minute))
		r.task.mu.Unlock()
		*sent = append(*sent, sentRun{cmd, time.Duration(job.TimeoutS) * time.Second, silent})
		res := answer(cmd)
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		if j := r.c.jobs[job.JobID]; j != nil && j.wait != nil {
			j.Status = res.Status
			j.wait <- res
			j.wait = nil
		}
	}
	return sent
}

func ranTo(code int, out string) *JobResult {
	b, _ := json.Marshal(ExecOutput{ExitCode: code, StdoutTail: out})
	return &JobResult{Status: "succeeded", Output: b}
}

func (t *Task) waitsForTests() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.quietRuns.until) > 0
}

func TestAnAgentsTestsGetTheTestTimeOnTheNode(t *testing.T) {
	r, a := agentRig(t, nil)
	r.task.TestMinutes = 30
	late := false
	sent := r.runsOnNode(t, func(string) *JobResult {
		time.Sleep(50 * time.Millisecond) // more than one step of Windows' clock, so that the run took time
		if late {
			return &JobResult{Status: "timed_out", Output: json.RawMessage(`{}`)}
		}
		return ranTo(0, "OK")
	})
	run := func(cmd string) (string, sentRun) {
		t.Helper()
		n := len(*sent)
		out := a.execute(context.Background(), call("c", "run", `{"command":"`+cmd+`"}`))
		if len(*sent) != n+1 {
			t.Fatalf("%q was sent %d times: %s", cmd, len(*sent)-n, out)
		}
		if r.task.waitsForTests() {
			t.Errorf("after %q the task still counts as running tests", cmd)
		}
		return out, (*sent)[n]
	}
	if _, s := run("python3 -m unittest test_dice"); s.limit != 30*time.Minute || s.stalled || a.testTime == 0 {
		t.Errorf("a test: %+v, test time %v", s, a.testTime)
	}
	was := a.testTime
	if _, s := run("python3 dice.py"); s.limit != agentRunLimit || !s.stalled || a.testTime != was {
		t.Errorf("another command: %+v, test time %v", s, a.testTime-was)
	}
	late = true
	if out, _ := run("python3 -m unittest"); !strings.Contains(out, "timed out after 30m0s. Outpost runs the whole") {
		t.Errorf("%q", out)
	}
	a.testTime = r.task.agentTestBudget() // all used
	if out, s := run("python3 -m unittest test_dice"); s.limit != agentRunLimit || !strings.Contains(out, "timed out after 5m0s. ") || !strings.Contains(out, ". No time is left") {
		t.Errorf("with the time used up: %+v %q", s, out)
	}
}

// The task's own runs of the tests, on its files and on the files as they were.
func TestOwnTestRunsAreNoStall(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{}}, []string{"<<<FILE dice.py>>>\nroll = 3\n<<<END>>>"})
	r.task.TestMinutes = 30
	if err := r.task.writeFile("dice.py", "roll = 2\n"); err != nil {
		t.Fatal(err)
	}
	sent := r.runsOnNode(t, func(string) *JobResult {
		return ranTo(1, unitFails("3", "test_dice:no").StdoutTail+unitFails("3", "test_dice:no").StderrTail)
	})
	r.c.testAndFix(shortCtx(t), r.task)
	if len(*sent) < 2 || !strings.Contains(r.logs(), "on the unchanged files") {
		t.Fatalf("%d runs\n%s", len(*sent), r.logs())
	}
	for _, s := range *sent {
		if s.limit != 30*time.Minute || s.stalled {
			t.Errorf("%+v", s)
		}
	}
	if r.task.waitsForTests() {
		t.Error("the task still counts as running tests")
	}
}

// The tries after the first have a set time together: an agent's tests must leave room for the run that judges the try.
func TestAgentTestsLeaveRoomWhereTheTimeIsSet(t *testing.T) {
	tk := agentTask(t, nil)
	tk.TestMinutes = 30
	a := (&Controller{}).newAgent(tk, "", "Try 2", "sys", "user", "", []agentTool{toolRun})
	for _, tc := range []struct {
		left, want time.Duration
		apart      bool
	}{{2 * time.Hour, 30 * time.Minute, true}, {time.Hour, 10 * time.Minute, true}, {52 * time.Minute, agentRunLimit, false}} {
		ctx, cancel := context.WithTimeout(context.Background(), tc.left)
		got, apart := a.commandLimit(ctx, true)
		cancel()
		if got.Round(time.Minute) != tc.want || apart != tc.apart {
			t.Errorf("with %v left: %v, %v", tc.left, got, apart)
		}
	}
	tk.TestMinutes = 1 // less than any other command gets
	if got, apart := a.commandLimit(context.Background(), true); got != agentRunLimit || !apart {
		t.Errorf("a test limit of one minute: %v, %v", got, apart)
	}
}
