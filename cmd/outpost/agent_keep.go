package main

// A question of an agent outlives a restart of the controller.
//
// An agent that asks something (ask_user, or a yes to a command) waits in memory. Its conversation at that moment is
// written to the task's folder (keptFile), so a restart loses neither the question nor what the agent had found out:
// loadTasks leaves the question open and the task interrupted, the answer (goOnAnswered) or Resume starts the task again,
// and the agent that asked goes on from its question instead of from its first prompt (agentRun.takeUp).
//
// So a task that does nothing but wait for a person does not hold an update of the controller (onlyAsksLocked).
// A question without a kept conversation (a further try of a local task, whose files a restart puts back, or one that
// could not be saved) still does.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// keptAsk is an agent's conversation when it asked. In memory (Task.kept) it is without Msgs and Seen.
type keptAsk struct {
	Msg     string                     `json:"msg"` // the question's message
	Key     string                     `json:"key"` // which agent goes on with it: keepFix, or keepSub and the subtask's id
	Round   int                        `json:"round"`
	Fix     int                        `json:"fix"` // the fix round it was, from 0
	Tests   map[string]string          `json:"tests,omitempty"`
	Msgs    []agentMsg                 `json:"msgs,omitempty"`
	Seen    map[string]map[string]bool `json:"seen,omitempty"`
	Written []string                   `json:"written,omitempty"`
	Calls   int                        `json:"calls"`
	Active  time.Duration              `json:"active"`
	Tested  time.Duration              `json:"tested,omitempty"` // test time, which has its own budget
	Nudged  bool                       `json:"nudged,omitempty"`
	Warned  bool                       `json:"warned,omitempty"`
	Cuts    int                        `json:"cuts,omitempty"`
}

const (
	keepFix = "fix"
	keepSub = "sub:"
)

const restartAsked = "The controller restarted while this task waited for your answer. It goes on where it stopped once you answer the question above."

// keptFile is where the conversation behind a question is; "" for an id that is none of ours.
func (t *Task) keptFile(msg string) string {
	if t.dir == "" || msg == "" || filepath.Base(msg) != msg {
		return ""
	}
	return filepath.Join(t.dir, "ask-"+msg+".json")
}

// keepAsk saves the conversation for the question msg. undone is how many counted calls have no result in it yet.
func (a *agentRun) keepAsk(msg string, undone int) {
	t := a.t
	if a.keep == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	file := t.keptFile(msg)
	if t.deleted || file == "" {
		return
	}
	k := keptAsk{Msg: msg, Key: a.keep, Round: t.Round, Fix: a.fix, Msgs: a.msgs, Seen: a.seen, Written: a.Written,
		Calls: a.Calls - undone, Active: a.active, Tested: a.testTime, Nudged: a.nudged, Warned: a.warned, Cuts: a.cuts}
	if a.keep == keepFix {
		k.Tests = t.testsWere
	}
	b, err := json.Marshal(k)
	if err == nil {
		err = writeFileAtomic(file, b, 0o600)
	}
	if err != nil {
		log.Printf("task %s: could not keep what an agent worked out before its question, so a restart would lose it: %v", t.ID, explainErr(err))
		return
	}
	k.Msgs, k.Seen = nil, nil
	if t.kept == nil {
		t.kept = map[string]*keptAsk{}
	}
	t.kept[msg] = &k
	if a.kept != "" && a.kept != msg {
		t.dropKeptLocked(a.kept)
	}
	a.kept = msg
}

// dropKeptLocked forgets the conversation behind a question. t.mu is held.
func (t *Task) dropKeptLocked(msg string) {
	if t.kept[msg] == nil {
		return
	}
	delete(t.kept, msg)
	if err := os.Remove(t.keptFile(msg)); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("task %s: %v", t.ID, explainErr(err))
	}
}

// closeAskLocked ends a question that nobody waits for any more. t.mu is held.
func (t *Task) closeAskLocked(msg string) {
	t.dropKeptLocked(msg)
	t.settleAskLocked(msg)
}

// settleAskLocked marks a question as no longer open. t.mu is held.
func (t *Task) settleAskLocked(msg string) {
	for i := range t.Messages {
		if t.Messages[i].ID == msg {
			t.Messages[i].Pending = false
		}
	}
}

func (t *Task) settleAsk(msg string) {
	t.mu.Lock()
	t.settleAskLocked(msg)
	t.saveLocked()
	t.mu.Unlock()
}

// closeKeptLocked ends every question whose conversation was kept: the work they were asked for is over or starts
// anew. It reports whether there was one. t.mu is held.
func (t *Task) closeKeptLocked() bool {
	any := len(t.kept) > 0
	for msg := range t.kept {
		t.closeAskLocked(msg)
	}
	return any
}

// closeKeptOf is closeKeptLocked for one agent's questions.
func (t *Task) closeKeptOf(key string) (any bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for msg, k := range t.kept {
		if k.Key == key {
			t.closeAskLocked(msg)
			any = true
		}
	}
	if any {
		t.saveLocked()
	}
	return any
}

// closeFixAsk ends the question of a fix after failing checks that did not start again after a restart.
func (t *Task) closeFixAsk() {
	if t.closeKeptOf(keepFix) {
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "The fix that asked the question above did not start again after the controller restarted, so its answer is not needed any more."})
	}
}

// askTold notes that the project chat has heard of a question (loadTasks tells it otherwise).
func (t *Task) askTold(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.Messages {
		if t.Messages[i].ID == msg && !t.Messages[i].Told {
			t.Messages[i].Told = true
			t.saveLocked()
		}
	}
}

// tellAskLocked reports whether an open question was cut off before the project chat heard of it, and notes that it is
// told now. t.mu is held, or t is not shared yet.
func (t *Task) tellAskLocked() (tell bool) {
	for i := range t.Messages {
		if m := &t.Messages[i]; m.Pending && t.kept[m.ID] != nil && !m.Told {
			m.Told, tell = true, true
		}
	}
	return tell
}

// restarting is true from the moment nothing holds the controller's restart any more until it is replaced, or was not.
func (c *Controller) restarting() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return controllerClosing.Load() || c.restartHold.active() && c.restartHold.State == "restarting"
}

// endKept is deferred around an agent's run: the conversation is kept past it only when the run is to be repeated (its
// node went away) or was ended from outside, which has its own end for the question.
func (t *Task) endKept(ctx context.Context, key string, err error) {
	if ctx.Err() == nil && (err == nil || !isNodeProblem(err)) {
		t.closeKeptOf(key)
	}
}

// keptFor is the newest question an agent of this round is to go on with, or nil.
func (t *Task) keptFor(key string) *keptAsk {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.keptForLocked(key)
}

func (t *Task) keptForLocked(key string) *keptAsk {
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if k := t.kept[t.Messages[i].ID]; k != nil && k.Key == key && k.Round == t.Round {
			return k
		}
	}
	return nil
}

// loadKept finds the conversations a restart left, and closes every question that has none. t is not shared yet.
func (t *Task) loadKept() {
	t.kept = nil
	for i := range t.Messages {
		m := &t.Messages[i]
		if m.Kind != "agent_question" {
			m.Pending = false
			continue
		}
		k, err := t.readKept(m.ID)
		if err != nil || k.Round != t.Round || m.Superseded {
			m.Pending = false // no agent is waiting after a restart
			if !errors.Is(err, os.ErrNotExist) {
				_ = os.Remove(t.keptFile(m.ID))
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("task %s: the question %s cannot be gone on with after the restart: %v", t.ID, m.ID, explainErr(err))
			}
			continue
		}
		k.Msgs, k.Seen = nil, nil
		if t.kept == nil {
			t.kept = map[string]*keptAsk{}
		}
		t.kept[m.ID] = k
	}
}

func (t *Task) readKept(msg string) (*keptAsk, error) {
	file := t.keptFile(msg)
	if file == "" {
		return nil, os.ErrNotExist
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var k keptAsk
	if err := json.Unmarshal(b, &k); err != nil {
		return nil, err
	}
	if k.Msg != msg || k.Key == "" || len(k.Msgs) == 0 {
		return nil, fmt.Errorf("%s is not complete", filepath.Base(file))
	}
	return &k, nil
}

// waitsForAnswerLocked reports whether the task has a kept question that is still open. t.mu is held.
func (t *Task) waitsForAnswerLocked() bool {
	return slices.ContainsFunc(t.Messages, func(m TaskMessage) bool { return m.Pending && t.kept[m.ID] != nil })
}

// onlyAsksLocked reports whether all of a working task waits for a person's answer that a restart would not lose. t.mu
// is held. What could start next is no work yet: a restart leaves it as pending as it was.
func (t *Task) onlyAsksLocked() bool {
	if len(t.asks) == 0 || t.loadingModelsLocked() || taskLive.hasCalls(t.ID) {
		return false
	}
	for id := range t.asks {
		if t.kept[id] == nil {
			return false
		}
	}
	return !slices.ContainsFunc(t.Subtasks, func(s *SubtaskState) bool {
		return !s.Waiting && (s.Status == "running" || s.Status == "written" || s.Status == "reviewing")
	})
}

// takeUp puts the agent back to where it asked, when it is the one a kept question belongs to, and returns the calls of
// its last step that have no result yet: the one that asked comes first, and ask finds the answer.
func (a *agentRun) takeUp() (left []toolCall, ok bool) {
	if a.keep == "" {
		return nil, false
	}
	t := a.t
	head := t.keptFor(a.keep)
	if head == nil {
		return nil, false
	}
	k, err := t.readKept(head.Msg)
	at := -1
	if err == nil {
		for i, m := range k.Msgs {
			if m.Role == "assistant" && len(m.Calls) > 0 {
				at = i
			}
		}
	}
	if at < 0 {
		t.logf("warn", "%s: what it had worked out before its question could not be read, so it starts over.", a.label)
		t.closeKeptOf(a.keep)
		return nil, false
	}
	a.msgs, a.seen, a.Written, a.Calls, a.active = k.Msgs, k.Seen, k.Written, k.Calls, k.Active
	a.testTime, a.nudged, a.warned, a.cuts = k.Tested, k.Nudged, k.Warned, k.Cuts
	a.kept = k.Msg
	done := 0
	for _, m := range k.Msgs[at+1:] {
		if m.Role == "tool" { // every call has one result, in order
			done++
		}
	}
	if calls := k.Msgs[at].Calls; done < len(calls) { // else it had its answer, and only the next step was missing
		left, a.back = calls[done:], k.Msg
	}
	t.logf("info", "%s: going on from its question.", a.label)
	return left, true
}

// askedBeforeLocked looks whether question is the one the agent is back at. answered: the person has answered it meanwhile;
// else id is its message, to wait at again, or "" for a new question. t.mu is held.
func (a *agentRun) askedBeforeLocked(question string) (id, answer string, answered bool) {
	if a.back == "" {
		return "", "", false
	}
	t := a.t
	back := a.back
	a.back = ""
	same := false
	for _, m := range t.Messages {
		switch {
		case m.ID == back:
			same = m.Text == question
		case same && m.Kind == "agent_answer" && m.For == back:
			return "", m.Text, true
		}
	}
	if same {
		return back, "", false
	}
	t.closeAskLocked(back)
	return "", "", false
}

// goOnAnswered starts a task again that a restart had left waiting for this answer. One that is held for another
// reason (its project is paused, its spending cap) has the answer when that ends.
func (c *Controller) goOnAnswered(t *Task) {
	t.actMu.Lock() // as taskAct: not beside a click
	defer t.actMu.Unlock()
	t.mu.Lock()
	status, from := t.Status, t.PausedFrom
	held := status != "interrupted" || t.ProjectPaused || t.AutoResume || from == "paused_cap" || t.deleted
	t.mu.Unlock()
	if !held {
		c.restartTask(t, status, from, "Going on with your answer.")
	}
}
