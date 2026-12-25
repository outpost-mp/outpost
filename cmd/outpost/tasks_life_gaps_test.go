package main

// What a person can do to a task: send a note, answer, stop, resume, run again, edit the plan, download and delete.
// Each action is tried in every state, since doing one in the wrong state is what loses work.

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// lifeRig is a task with an approved plan (one subtask done, one failed) in this state. Work it starts waits behind
// another task of the project (state "queued"); a planner that is started never answers (state "planning").
func lifeRig(t *testing.T, status string) *planRig {
	t.Helper()
	r := newPlanRig(t, "")
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) }) // before the tasks are retired, which waits for them
	r.hook = func(int) { <-hold }
	now := time.Now()
	tk := r.task
	tk.Status, tk.Title, tk.Approved, tk.Ended, tk.Plan = status, "Dice Game!", &now, &now, samplePlan()
	tk.Subtasks = []*SubtaskState{{ID: "s1", Status: "done", Node: "n1", Attempts: 1}, {ID: "s2", Status: "failed", Node: "n1", Attempts: 3, Error: "bad", ReviewNote: "x", Started: &now, Ended: &now}}
	tk.Error, tk.TestStatus, tk.TestOutput, tk.FixRounds, tk.BuildStatus, tk.BuildOutput, tk.CapUSD = "bad", "failing", "x", 3, "failed", "y", 1
	tk.Touched, tk.Asked, tk.Declined, tk.Steering = []string{"a.txt"}, true, true, []string{"old"}
	return r
}

// clean reports what is left of the last run's results.
func (r *planRig) left() string {
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	tk := r.task
	return fmt.Sprint(tk.Error, tk.TestStatus, tk.TestOutput, tk.FixRounds, tk.BuildStatus, tk.BuildOutput, tk.PausedFrom, tk.Ended != nil)
}

const nothingLeft = "0false"

func (r *planRig) waitFor(t *testing.T, status string) {
	t.Helper()
	there := func() bool {
		if status == "queued" { // the status comes first; the run writes nothing more after its line in the chat
			return r.task.statusNow() == status && strings.Contains(r.lastMsgs(3), "Another task in this project is not finished: it is still working, or it needs you")
		}
		return r.task.statusNow() == status
	}
	for deadline := time.Now().Add(20 * time.Second); !there(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still %s, want %s\n%s", r.task.statusNow(), status, r.logs())
		}
	}
}

func (r *planRig) lastMsgs(n int) string {
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	var out []string
	for _, m := range r.task.Messages[max(0, len(r.task.Messages)-n):] {
		out = append(out, fmt.Sprintf("%s %s %d: %s", m.Role, m.Kind, m.Round, m.Text))
	}
	return strings.Join(out, "\n")
}

var allStatuses = []string{"planning", "awaiting_answers", "awaiting_approval", "queued", "running", "testing", "building", "fixing", "paused_cap", "done", "failed", "cancelled", "interrupted"}

func TestSendingAMessageInEachState(t *testing.T) {
	for _, status := range allStatuses {
		t.Run(status, func(t *testing.T) {
			r := lifeRig(t, status)
			w := post(r.c, r.c.handleTaskMessage, "t1", `{"text":" two dice "}`)
			if status == "queued" {
				if w.Code != 409 {
					t.Errorf("%d", w.Code)
				}
				return
			}
			if w.Code != 200 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			tk := r.task
			switch status {
			case "planning":
				if len(tk.Queued) != 1 || tk.Queued[0].Text != "two dice" || len(tk.Messages) != 1 {
					t.Errorf("%+v", tk.Queued)
				}
			case "awaiting_answers", "awaiting_approval":
				kind := map[string]string{"awaiting_answers": "answers", "awaiting_approval": "text"}[status]
				if r.lastMsgs(1) != "user "+kind+" 1: two dice" || tk.statusNow() != "planning" || tk.Plan == nil {
					t.Errorf("%s, %s", r.lastMsgs(1), tk.statusNow())
				}
			case "running", "testing", "building", "fixing", "paused_cap":
				if !slices.Equal(tk.Steering, []string{"old", "two dice"}) || !strings.HasPrefix(r.lastMsgs(2), "user steer 1: two dice\nevent event 1: Noted.") || tk.Status != status {
					t.Errorf("%v\n%s\n%s", tk.Steering, r.lastMsgs(2), tk.Status)
				}
			default: // a follow-up
				if r.lastMsgs(1) != "user text 2: two dice" || tk.statusNow() != "planning" || r.left() != nothingLeft {
					t.Errorf("%s, %s, left %s", r.lastMsgs(1), tk.statusNow(), r.left())
				}
				tk.mu.Lock()
				if tk.Plan != nil || tk.Approved != nil || len(tk.Subtasks) != 0 || tk.Asked || tk.Declined || tk.Steering != nil || tk.Touched != nil {
					t.Errorf("left over: %+v", tk)
				}
				tk.mu.Unlock()
			}
		})
	}
	r := lifeRig(t, "paused_cap")
	r.task.PausedFrom = "planning"
	if w := post(r.c, r.c.handleTaskMessage, "t1", `{"text":"x"}`); w.Code != 200 || len(r.task.Queued) != 1 {
		t.Errorf("paused while planning: %d, %v", w.Code, r.task.Queued)
	}
	for id, body := range map[string]string{"gone": `{"text":"x"}`, "t1": `{"text":" "}`} {
		if w := post(r.c, r.c.handleTaskMessage, id, body); w.Code != map[string]int{"gone": 404, "t1": 400}[id] {
			t.Errorf("%s: %d", id, w.Code)
		}
	}
}

func TestAMessageWithAPicture(t *testing.T) {
	pic := tinyPNG(t)
	msg := `{"text":"like this","images":[{"name":"a.png","data":"` + pic + `"}]}`
	r := lifeRig(t, "done")
	if w := post(r.c, r.c.handleTaskMessage, "t1", msg); w.Code != 400 || !strings.Contains(w.Body.String(), "cannot read images") || r.task.Round != 1 {
		t.Errorf("a model without sight: %d %s", w.Code, w.Body)
	}
	r.c.models["coder-30b"] = &ModelRec{Name: "coder-30b", HFFiles: []string{"mmproj-x.gguf"}}
	if w := post(r.c, r.c.handleTaskMessage, "t1", `{"text":"x","images":[{"name":"a.png","data":"!"}]}`); w.Code != 400 {
		t.Errorf("a broken picture: %d", w.Code)
	}
	if w := post(r.c, r.c.handleTaskMessage, "t1", msg); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.task.mu.Lock()
	m := r.task.Messages[len(r.task.Messages)-1]
	r.task.mu.Unlock()
	if len(m.Images) != 1 || m.Round != 2 {
		t.Errorf("%+v", m)
	}
	r = lifeRig(t, "running")
	if w := post(r.c, r.c.handleTaskMessage, "t1", msg); w.Code != 409 || len(r.task.Steering) != 1 {
		t.Errorf("while it works: %d", w.Code)
	}
}

func TestNotesThatWaitForThePlanner(t *testing.T) {
	r := lifeRig(t, "planning")
	r.task.Queued = []QueuedNote{{ID: "q1", Text: "one"}, {ID: "q2", Text: "two"}, {ID: "q3", Text: "three"}}
	drop := func(id, note string) int {
		q := httptest.NewRequest("DELETE", "/", nil)
		q.SetPathValue("id", id)
		q.SetPathValue("note", note)
		w := httptest.NewRecorder()
		r.c.handleRemoveQueued(w, q)
		return w.Code
	}
	if a, b, c := drop("t1", "q2"), drop("t1", "q2"), drop("no", "q1"); a != 200 || b != 409 || c != 404 || len(r.task.Queued) != 2 || r.task.Queued[1].Text != "three" {
		t.Errorf("%d %d %d %+v", a, b, c, r.task.Queued)
	}
	if w := post(r.c, r.c.handleSendNow, "t1", ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(r.lastMsgs(2), "three") && time.Now().Before(deadline); {
		time.Sleep(2 * time.Millisecond)
	}
	if got := r.lastMsgs(3); !strings.HasPrefix(got, "event event 1: Sent now.") || !strings.HasSuffix(got, "user text 1: one\nuser text 1: three") {
		t.Errorf("%s", got)
	}
	if w := post(r.c, r.c.handleSendNow, "t1", ""); w.Code != 409 {
		t.Errorf("with nothing waiting: %d", w.Code)
	}
	for status, from := range map[string]string{"paused_cap": "planning", "running": "", "done": "planning"} {
		r := lifeRig(t, status)
		r.task.PausedFrom, r.task.Queued = from, []QueuedNote{{ID: "q", Text: "x"}}
		if w := post(r.c, r.c.handleSendNow, "t1", ""); (w.Code == 200) != (status == "paused_cap") {
			t.Errorf("%s: %d", status, w.Code)
		}
	}
	if w := post(r.c, r.c.handleSendNow, "no", ""); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func TestAnsweringThePlanner(t *testing.T) {
	r := lifeRig(t, "awaiting_answers")
	r.task.addMsg(TaskMessage{Role: "assistant", Kind: "questions", Questions: []Question{{ID: "q1", Question: "Colour?"}, {ID: "q2", Question: "Size?"}}})
	for body, code := range map[string]int{"{": 400} {
		if w := post(r.c, r.c.handleTaskAnswers, "t1", body); w.Code != code {
			t.Errorf("%q: %d", body, w.Code)
		}
	}
	if w := post(r.c, r.c.handleTaskAnswers, "t1", `{"answers":{"q1":["red","blue"]},"note":" be quick "}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := r.lastMsgs(1); got != "user answers 1: Colour? → red, blue\nSize? → (no preference; you decide)\nbe quick" {
		t.Errorf("%q", got)
	}
	if w := post(r.c, r.c.handleTaskAnswers, "t1", `{"note":"again"}`); w.Code != 409 {
		t.Errorf("twice: %d", w.Code)
	}
	if w := post(r.c, r.c.handleTaskAnswers, "no", `{}`); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
	r = lifeRig(t, "awaiting_answers")
	if w := post(r.c, r.c.handleTaskAnswers, "t1", `{"note":" "}`); w.Code != 400 || r.task.Status != "awaiting_answers" {
		t.Errorf("nothing said: %d, %s", w.Code, r.task.Status)
	}
}

func TestAnsweringAnAgent(t *testing.T) {
	r := lifeRig(t, "running")
	r.task.addMsg(TaskMessage{Role: "assistant", Kind: "agent_question", Text: "Which port?", Pending: true})
	id := r.task.Messages[1].ID
	ch := make(chan string, 1)
	r.task.asks = map[string]chan string{id: ch}
	r.task.mu.Lock()
	if s := r.task.summaryLocked(); !s.NeedsYou {
		t.Error("the list does not say that it waits")
	}
	r.task.mu.Unlock()
	for _, x := range []struct {
		id, body string
		code     int
	}{{"no", `{"id":"` + id + `","answer":"80"}`, 404}, {"t1", `{"id":"` + id + `","answer":" "}`, 400}, {"t1", `{"id":"m9","answer":"80"}`, 409},
		{"t1", `{"id":"` + id + `","answer":" 80 "}`, 200}, {"t1", `{"id":"` + id + `","answer":"81"}`, 409}} {
		if w := post(r.c, r.c.handleAgentAnswer, x.id, x.body); w.Code != x.code {
			t.Errorf("%+v: %d %s", x, w.Code, w.Body)
		}
	}
	if got := <-ch; got != "80" || r.lastMsgs(1) != "user agent_answer 1: 80" || r.task.Messages[1].Pending {
		t.Errorf("%q, %s", got, r.lastMsgs(1))
	}
}

func TestStoppingATaskInEachState(t *testing.T) {
	for _, status := range allStatuses {
		r := lifeRig(t, status)
		stopped := false
		r.task.AutoResume, r.task.cancel = true, func() { stopped = true }
		w := post(r.c, r.c.handleCancelTask, "t1", "")
		over := taskEnded(status)
		if (w.Code == 409) != over || stopped == over || r.task.AutoResume != over {
			t.Errorf("%s: %d, stopped %v, resumes %v", status, w.Code, stopped, r.task.AutoResume)
		}
		if !over && (r.task.statusNow() != "cancelled" || !strings.Contains(r.lastMsgs(1), "Files written so far are kept")) {
			t.Errorf("%s: now %s", status, r.task.statusNow())
		}
	}
	r := lifeRig(t, "running")
	if w := post(r.c, r.c.handleCancelTask, "no", ""); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func TestResumingATask(t *testing.T) {
	for name, x := range map[string]struct {
		status, from string
		set          func(*Task)
		want, says   string
	}{
		"failed at work":         {"failed", "", nil, "queued", "Trying again: 1 failed subtask run again; finished ones are kept."},
		"cut off at work":        {"interrupted", "running", nil, "queued", "Resumed."},
		"cut off while planning": {"interrupted", "planning", nil, "planning", "Resumed."},
		"no plan yet":            {"failed", "", func(t *Task) { t.Plan, t.Approved = nil, nil }, "planning", "Resumed."},
		"a plan nobody approved": {"interrupted", "paused_cap", func(t *Task) { t.Approved = nil; t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan"}) }, "awaiting_approval", "Resumed."},
		"while revising a plan":  {"interrupted", "paused_cap", func(t *Task) { t.Approved = nil }, "planning", "Resumed."},
	} {
		t.Run(name, func(t *testing.T) {
			r := lifeRig(t, x.status)
			r.task.PausedFrom, r.task.AutoResume = x.from, true
			if x.set != nil {
				x.set(r.task)
			}
			if w := post(r.c, r.c.handleResumeTask, "t1", `{"cap_usd":7}`); w.Code != 200 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			r.waitFor(t, x.want)
			r.task.mu.Lock()
			defer r.task.mu.Unlock()
			if r.task.Error != "" || r.task.PausedFrom != "" || r.task.AutoResume || r.task.CapUSD != 7 {
				t.Errorf("%+v", r.task)
			}
			said := false
			for _, m := range r.task.Messages {
				said = said || m.Kind == "event" && m.Text == x.says
			}
			if !said {
				t.Errorf("does not say %q", x.says)
			}
			if again := r.task.Subtasks[1].Status == "pending"; again != (x.status == "failed" && x.want == "queued") {
				t.Errorf("the failed subtask is %s", r.task.Subtasks[1].Status)
			}
		})
	}
	r := lifeRig(t, "paused_cap")
	r.task.resume = make(chan struct{}, 1)
	if w := post(r.c, r.c.handleResumeTask, "t1", `{"cap_usd":9}`); w.Code != 200 || len(r.task.resume) != 1 || r.task.CapUSD != 9 {
		t.Errorf("paused at its cap: %d, cap %v", w.Code, r.task.CapUSD)
	}
	if w := post(r.c, r.c.handleResumeTask, "no", `{}`); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

// A refused Resume changes neither the cap nor the planner.
func TestAResumeThatIsRefused(t *testing.T) {
	for _, x := range []struct {
		status, body string
		code         int
	}{{"running", `{"cap_usd":9,"planner":"node:n1"}`, 409}, {"done", `{"cap_usd":9}`, 409}, {"failed", `{"cap_usd":9,"planner":"node:gone"}`, 409}, {"failed", `{"cap_usd":9,"planner":"claude"}`, 409}, {"failed", `{"cap_usd":9,"planner":"openrouter"}`, 409}} {
		r := lifeRig(t, x.status)
		if w := post(r.c, r.c.handleResumeTask, "t1", x.body); w.Code != x.code || r.task.CapUSD != 1 || r.task.Planner != "node:n1" || r.task.Status != x.status {
			t.Errorf("%+v: %d %s, cap %v, planner %s", x, w.Code, w.Body, r.task.CapUSD, r.task.Planner)
		}
	}
}

func TestResumingWithAnotherPlanner(t *testing.T) {
	r := lifeRig(t, "failed")
	var err error
	if r.c.settings.OpenRouterKeyEnc, err = r.c.encrypt("test-key"); err != nil {
		t.Fatal(err)
	}
	if w := post(r.c, r.c.handleResumeTask, "t1", `{"planner":"openrouter"}`); w.Code != 409 || !strings.Contains(w.Body.String(), "pick an OpenRouter model") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	r.c.settings.OpenRouterModel = "x/y"
	if w := post(r.c, r.c.handleResumeTask, "t1", `{"planner":"openrouter"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	if r.task.Planner != "openrouter" || r.task.ORModel != "x/y" {
		t.Errorf("%s %s", r.task.Planner, r.task.ORModel)
	}
}

func TestRunningAPlanAgain(t *testing.T) {
	r := lifeRig(t, "failed")
	if w := post(r.c, r.c.handleRerunPlan, "t1", `{"mode":"failed","cap_usd":4}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"reset":1`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.waitFor(t, "queued")
	tk := r.task
	if s := *tk.Subtasks[1]; s.Status != "pending" || s.Node != "" || s.Attempts != 0 || s.Error != "" || s.ReviewNote != "" || s.Started != nil || s.Ended != nil {
		t.Errorf("%+v", s)
	}
	if tk.Subtasks[0].Status != "done" || tk.CapUSD != 4 || tk.Round != 1 || r.left() != nothingLeft {
		t.Errorf("round %d, cap %v, left %s", tk.Round, tk.CapUSD, r.left())
	}
	if !strings.Contains(r.lastMsgs(2), "1 failed subtask run again; finished ones are kept") {
		t.Errorf("%s", r.lastMsgs(2))
	}

	r = lifeRig(t, "done")
	r.task.Subtasks[1].Status = "done"
	if w := post(r.c, r.c.handleRerunPlan, "t1", `{"mode":"failed"}`); w.Code != 200 || r.task.CapUSD != 1 {
		t.Fatalf("%d", w.Code)
	}
	r.waitFor(t, "queued")
	if !strings.Contains(r.lastMsgs(2), "no subtask failed, so the tests and fixes run again") {
		t.Errorf("%s", r.lastMsgs(2))
	}

	r = lifeRig(t, "cancelled")
	r.task.Artifacts = []Artifact{{}}
	if w := post(r.c, r.c.handleRerunPlan, "t1", `{"cap_usd":4}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"round":2`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.waitFor(t, "queued")
	tk = r.task
	if tk.Round != 2 || len(tk.Subtasks) != 2 || tk.Subtasks[0].Status != "pending" || tk.CapUSD != 4 || tk.Artifacts != nil || tk.Declined || tk.Steering != nil || tk.Touched != nil || r.left() != nothingLeft {
		t.Errorf("%+v, left %s", tk, r.left())
	}
	if got := r.lastMsgs(3); !strings.HasPrefix(got, "assistant plan 2: \nevent event 2: You approved the plan again; it runs from the start as request 2.") {
		t.Errorf("%s", got)
	}

	for name, x := range map[string]struct {
		status, body string
		set          func(*Task)
		code         int
	}{
		"an unknown way":  {"done", `{"mode":"half"}`, nil, 400},
		"cut off":         {"interrupted", `{}`, nil, 409},
		"working":         {"testing", `{}`, nil, 409},
		"never approved":  {"cancelled", `{}`, func(t *Task) { t.Approved = nil }, 409},
		"no plan":         {"failed", `{}`, func(t *Task) { t.Plan = nil }, 409},
		"no such planner": {"done", `{}`, func(t *Task) { t.Planner = "node:gone" }, 409},
	} {
		r := lifeRig(t, x.status)
		if x.set != nil {
			x.set(r.task)
		}
		if w := post(r.c, r.c.handleRerunPlan, "t1", x.body); w.Code != x.code || r.task.statusNow() != x.status || r.task.Subtasks[1].Status != "failed" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := post(r.c, r.c.handleRerunPlan, "no", `{}`); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func TestEditingAPlan(t *testing.T) {
	edited := func(more string) string {
		return `{"plan":{"title":"Dice 2","delete":["old.py"],"subtasks":[{"id":"s1","title":"Core","files":[" dice.py ",""],"instructions":"roll"},{"id":"s9","title":"New","files":["n.py"],"instructions":"x"}]}` + more + `}`
	}
	// Edited after the work, not run: the finished part keeps its state.
	r := lifeRig(t, "done")
	was := time.Now()
	r.task.FileOpsFor = &was
	if w := post(r.c, r.c.handleEditPlan, "t1", edited("")); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	tk := r.task
	if tk.Status != "done" || tk.Plan.Title != "Dice 2" || !slices.Equal(tk.Plan.Subtasks[0].Files, []string{"dice.py"}) || tk.Subtasks[0].Status != "done" || tk.Subtasks[1].ID != "s9" || tk.Subtasks[1].Status != "pending" || tk.FileOpsFor != nil {
		t.Errorf("%s, %+v, %+v", tk.Status, tk.Plan, tk.Subtasks)
	}
	// Edited before approval and run at once.
	r = lifeRig(t, "awaiting_approval")
	r.task.Approved, r.task.FileOpsFor = nil, nil
	r.task.addMsg(TaskMessage{Role: "assistant", Kind: "plan", Plan: samplePlan()})
	if w := post(r.c, r.c.handleEditPlan, "t1", edited(`,"run":true,"cap_usd":6`)); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.waitFor(t, "queued")
	if tk = r.task; tk.Approved == nil || tk.CapUSD != 6 || tk.Round != 1 || tk.Subtasks[0].Status != "pending" || !tk.Messages[1].Superseded || !strings.Contains(r.lastMsgs(2), "You approved the edited plan.") {
		t.Errorf("%+v\n%s", tk, r.lastMsgs(3))
	}
	// Edited after the work and run: from the start, as a new request.
	r = lifeRig(t, "failed")
	if w := post(r.c, r.c.handleEditPlan, "t1", edited(`,"run":true`)); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.waitFor(t, "queued")
	if tk = r.task; tk.Round != 2 || tk.Subtasks[0].Status != "pending" || tk.Messages[1].Kind != "plan" || !tk.Messages[1].Edited {
		t.Errorf("round %d, %+v", tk.Round, tk.Messages[1])
	}
	for name, x := range map[string]struct {
		status, body string
		set          func(*Task)
		code         int
	}{
		"no plan sent":      {"done", `{}`, nil, 400},
		"a bad plan":        {"done", `{"plan":{"title":"x","subtasks":[]}}`, nil, 400},
		"no plan to edit":   {"done", edited(""), func(t *Task) { t.Plan = nil }, 409},
		"never approved":    {"cancelled", edited(""), func(t *Task) { t.Approved = nil }, 409},
		"a design":          {"done", edited(""), func(t *Task) { t.Plan.Mockup = true }, 409},
		"no planner to run": {"done", edited(`,"run":true`), func(t *Task) { t.Planner = "node:gone" }, 409},
	} {
		r := lifeRig(t, x.status)
		if x.set != nil {
			x.set(r.task)
		}
		if w := post(r.c, r.c.handleEditPlan, "t1", x.body); w.Code != x.code || r.task.Subtasks[1].ID != "s2" || r.task.Round != 1 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := post(r.c, r.c.handleEditPlan, "no", edited("")); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func TestApprovingAPlan(t *testing.T) {
	r := lifeRig(t, "awaiting_approval")
	r.task.Approved, r.task.ModelSwaps = nil, []ModelSwap{{Node: "n1"}}
	for _, cap := range []string{"-1", "2000000"} {
		if w := post(r.c, r.c.handleApproveTask, "t1", `{"model_cap_gb":`+cap+`}`); w.Code != 400 || r.task.Approved != nil {
			t.Errorf("%s GB: %d", cap, w.Code)
		}
	}
	if w := post(r.c, r.c.handleApproveTask, "t1", `{"cap_usd":3,"keep_models":true,"model_cap_gb":12}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	r.waitFor(t, "queued")
	if tk := r.task; tk.Approved == nil || tk.CapUSD != 3 || !tk.KeepModels || tk.ModelCapGB != 12 || tk.ModelSwaps != nil || !strings.Contains(r.lastMsgs(2), "You approved the plan.") {
		t.Errorf("%+v\n%s", tk, r.lastMsgs(2))
	}
	if w := post(r.c, r.c.handleApproveTask, "t1", `{}`); w.Code != 409 {
		t.Errorf("twice: %d", w.Code)
	}
}

func TestAskingForAnotherPlan(t *testing.T) {
	for _, status := range allStatuses {
		r := lifeRig(t, status)
		w := post(r.c, r.c.handleReplanTask, "t1", `{"feedback":" smaller "}`)
		if ok := status == "awaiting_approval" || status == "failed"; (w.Code == 200) != ok || !ok && len(r.task.Messages) != 1 {
			t.Errorf("%s: %d", status, w.Code)
		} else if ok && (r.lastMsgs(1) != "user text 1: smaller" || r.task.statusNow() != "planning") {
			t.Errorf("%s: %s", status, r.lastMsgs(1))
		}
	}
}

func TestDownloadingATask(t *testing.T) {
	r := lifeRig(t, "done")
	tk := r.task
	get := func(q string) *httptest.ResponseRecorder { return askRound(r.c, r.c.handleDownloadTask, "t1", q) }
	names := func(w *httptest.ResponseRecorder) string {
		zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
		if err != nil {
			t.Fatalf("%v: %s", err, w.Body)
		}
		var out []string
		for _, f := range zr.File {
			out = append(out, f.Name)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	writeAt(t, filepath.Join(tk.repoDir(), "dice.py"), "one\n")
	writeAt(t, filepath.Join(tk.repoDir(), ".git", "config"), "secret\n")
	writeAt(t, filepath.Join(tk.artifactsDir(), "app"), "built\n")
	if err := os.Symlink("/etc/passwd", filepath.Join(tk.repoDir(), "link")); err != nil {
		t.Fatal(err)
	}
	w := get("")
	if names(w) != "dice.py" || w.Header().Get("Content-Disposition") != `attachment; filename="dice-game.zip"` {
		t.Errorf("%s, %s", names(w), w.Header())
	}
	zp := filepath.Join(tk.dir, "result.zip")
	old := time.Now().Add(-time.Hour)
	for _, f := range []string{zp, filepath.Join(tk.repoDir(), "dice.py"), tk.repoDir(), filepath.Join(tk.repoDir(), ".git")} {
		if err := os.Chtimes(f, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(zp, old.Add(time.Minute), old.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	keep := func() bool { st, err := os.Stat(zp); return err == nil && time.Since(st.ModTime()) > 30*time.Minute }
	if get(""); keep() {
		t.Log("the kept zip was made again") // only the lost work matters below
	}
	writeAt(t, filepath.Join(tk.repoDir(), "new.py"), "two\n")
	if got := names(get("")); got != "dice.py new.py" {
		t.Errorf("a file written since is not in it: %s", got)
	}
	w = get("artifacts=1")
	if got := names(w); got != "artifacts/app dice.py new.py" || !strings.Contains(w.Header().Get("Content-Disposition"), "dice-game-with-artifacts.zip") {
		t.Errorf("%s, %s", got, w.Header())
	}
	tk.Title = "???"
	if w = get(""); !strings.Contains(w.Header().Get("Content-Disposition"), `"t1.zip"`) {
		t.Errorf("%s", w.Header())
	}
	if w = askRound(r.c, r.c.handleDownloadTask, "no", ""); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
	if ls, _ := filepath.Glob(filepath.Join(tk.dir, "*.tmp")); len(ls) != 0 {
		t.Errorf("left %v", ls)
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Dice Game!": "dice-game", " --a  b-- ": "a-b", "Ünï": "n", "z9": "z9", "": "", strings.Repeat("ab", 40): strings.Repeat("ab", 30)} {
		if got := slug(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestReadingATasksFiles(t *testing.T) {
	r := lifeRig(t, "done")
	writeAt(t, filepath.Join(r.task.repoDir(), "sub", "a.txt"), "hello")
	writeAt(t, filepath.Join(r.task.dir, "secret.txt"), "no")
	get := func(q string) *httptest.ResponseRecorder { return askRound(r.c, r.c.handleTaskFile, "t1", q) }
	if w := get("path=sub/a.txt"); w.Code != 200 || w.Body.String() != "hello" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("%d %s %v", w.Code, w.Body, w.Header())
	}
	if w := get("path=sub/a.txt&download=1&view=1"); w.Code != 200 || w.Header().Get("Content-Disposition") != `attachment; filename="a.txt"` {
		t.Errorf("%d %v", w.Code, w.Header())
	}
	for q, code := range map[string]int{"path=../secret.txt": 400, "path=sub/a.txt&text=1": 400, "path=sub": 404, "path=gone": 404, "path=sub&view=1": 404, "path=gone&view=1": 404, "path=gone&text=1": 404} {
		if w := get(q); w.Code != code {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	if w := askRound(r.c, r.c.handleTaskFile, "no", "path=x"); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func TestTheTaskList(t *testing.T) {
	r := lifeRig(t, "done")
	sum := func() taskSummary {
		r.task.mu.Lock()
		defer r.task.mu.Unlock()
		return r.task.summaryLocked()
	}
	if s := sum(); s.Done != 1 || s.Total != 2 || s.NeedsYou || s.Resolved || s.Title != "Dice Game!" {
		t.Errorf("%+v", s)
	}
	for _, status := range allStatuses {
		r.task.Status, r.task.AutoResume = status, false
		want := slices.Contains([]string{"awaiting_answers", "awaiting_approval", "paused_cap", "interrupted"}, status)
		if s := sum(); s.NeedsYou != want {
			t.Errorf("%s: needs you %v", status, s.NeedsYou)
		}
	}
	if r.task.AutoResume = true; sum().NeedsYou {
		t.Error("it resumes on its own")
	}
	// Finished work is put away after a quiet day; failed work and what was opened again by hand is not.
	quiet := time.Now().Add(-autoResolveAfter - time.Minute)
	for _, x := range []struct {
		status string
		open   bool
		at     time.Time
		want   bool
	}{{"done", false, quiet, true}, {"done", false, quiet.Add(2 * time.Minute), false}, {"done", true, quiet, false}, {"failed", false, quiet, false}} {
		r.task.Status, r.task.KeepOpen, r.task.Messages[0].Time = x.status, x.open, x.at
		if sum().Resolved != x.want {
			t.Errorf("%+v", x)
		}
	}
	r.task.Title, r.task.Prompt = "", "First line\nsecond"
	if s := sum(); s.Title != "First line" {
		t.Errorf("%q", s.Title)
	}
	older := gapTask(t, r.c, r.c.projects["p1"], "t0", "", "done")
	older.Created, r.task.Created = time.Now().Add(-time.Hour), time.Now()
	if ls := r.c.taskSummaries(""); len(ls) != 2 || ls[0].ID != "t1" {
		t.Errorf("%+v", ls)
	}
	// By hand: put away, then opened again.
	for body, want := range map[string]bool{`{"resolved":true}`: true, `{"resolved":false}`: false} {
		r.task.Status, r.task.Ended, r.task.KeepOpen, r.task.Messages[0].Time = "failed", nil, !want, time.Now().Add(-time.Hour)
		if w := post(r.c, r.c.handleTaskMeta, "t1", body); w.Code != 200 || sum().Resolved != want || r.task.KeepOpen == want {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

func TestDeletingATask(t *testing.T) {
	r := lifeRig(t, "running")
	other := gapTask(t, r.c, r.c.projects["p1"], "t2", "", "done")
	if w := post(r.c, r.c.handleDeleteTask, "t1", ""); w.Code != 200 || there(r.task.dir) || r.c.getTask("t1") != nil || r.c.getTask("t2") != other {
		t.Errorf("%d, folder there %v", w.Code, there(r.task.dir))
	}
	if w := post(r.c, r.c.handleDeleteTask, "t1", ""); w.Code != 404 {
		t.Errorf("twice: %d", w.Code)
	}
	r.c.startTask(r.task, r.c.planTask)
	time.Sleep(20 * time.Millisecond)
	if len(r.asks) != 0 || there(r.task.dir) {
		t.Error("a deleted task started again")
	}
}

func TestATasksPage(t *testing.T) {
	r := lifeRig(t, "awaiting_approval")
	writeAt(t, filepath.Join(r.task.repoDir(), "a.py"), "abc")
	w := askRound(r.c, r.c.handleGetTask, "t1", "")
	var got struct {
		ID, Title     string
		Files         []repoFile
		PlannerLabel  string          `json:"planner_label"`
		WorkersOnline int             `json:"workers_online"`
		Estimate      json.RawMessage `json:"estimate"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != "t1" || got.Title != "Dice Game!" || len(got.Files) != 1 || got.Files[0].Path != "a.py" || got.Files[0].Bytes != 3 || got.PlannerLabel != "the local model on n1" || got.WorkersOnline != 1 || len(got.Estimate) == 0 || string(got.Estimate) == "null" {
		t.Errorf("%s", w.Body)
	}
	if w = askRound(r.c, r.c.handleGetTask, "no", ""); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func TestATaskThatCrashesIsMarkedFailed(t *testing.T) {
	r := lifeRig(t, "running")
	r.c.startTask(r.task, func(context.Context, *Task) { panic("boom") })
	r.waitFor(t, "failed")
	if r.task.mu.Lock(); r.task.Error != "boom" {
		t.Errorf("%q", r.task.Error)
	}
	r.task.mu.Unlock()
}

func TestTheResultLine(t *testing.T) {
	plan := &Plan{TestCommand: "make test"}
	for _, x := range []struct {
		t    *Task
		want string
	}{
		{&Task{TestStatus: "passed"}, "Done, and the tests pass. 0 subtasks."},
		{&Task{TestStatus: "passed", FixRounds: 1}, "Done, and the tests pass. 0 subtasks · 1 fix round."},
		{&Task{TestStatus: "failing", FixRounds: 2}, "Done, but the tests still fail after 2 fix rounds. The last test output is below. 0 subtasks."},
		{&Task{TestStatus: "skipped", Plan: plan}, "Done. The tests were not run because no node could run commands. Turn on Allow commands for a node on the Nodes page, then press Run the tests here. 0 subtasks."},
		{&Task{TestStatus: "skipped", Touched: []string{"a"}, Plan: &Plan{}}, "Done. This project has no automated tests. 0 subtasks."},
		{&Task{CostUSD: 0.5}, "Done. 0 subtasks · Cloud model cost so far " + fmtUSD(0.5) + "."},
		{&Task{Mockup: true, Plan: &Plan{Mockup: true}, Subtasks: make([]*SubtaskState, 3)}, "3 mockup variants are ready above. Pick one to build the real code from it, or reply to ask for changes."},
	} {
		if got := resultText(x.t); got != x.want {
			t.Errorf("%q, want %q", got, x.want)
		}
	}
}
