package main

import (
	"strings"
	"testing"
	"time"
)

// A task that was started on an answer the owner had not given, and what became of it once they had.
func TestHeldTaskAfterTheOwnerAnswered(t *testing.T) {
	old := askQuiet
	askQuiet = 0
	t.Cleanup(func() { askQuiet = old })
	u := func(s string) ChatMsg { return ChatMsg{Role: "user", Text: s, ByHand: true} }
	a := func(s string) ChatMsg { return ChatMsg{Role: "assistant", Text: s} }
	card := func(s string) ChatMsg { return ChatMsg{Role: "user", Text: s, Card: true, Picked: true, Typed: true} }
	const cli = "Build the command line with JSON output in result.json."
	for name, x := range map[string]struct {
		first  string    // what the owner asked for, askMeFirst or not
		later  []ChatMsg // in the thread that asked, after its question
		main   []ChatMsg // in the project chat, after the task was started
		do     func(c *Controller, p *Project, held *Task)
		status string
		says   string // in the reason, or in the answer that it is planned with
	}{
		"not answered":            {"Build a command line", nil, nil, nil, "awaiting_approval", "you have not answered"},
		"by a program":            {"Build a command line", []ChatMsg{{Role: "user", Text: "JSON"}}, nil, nil, "awaiting_approval", "you have not answered"},
		"asks how it goes":        {"Build a command line", []ChatMsg{u("What's the status of this?")}, nil, nil, "awaiting_approval", "you have not answered"},
		"what the plan has":       {"Build a command line", []ChatMsg{card("JSON"), a("Good.")}, nil, nil, "running", ""},
		"something else":          {"Build a command line", []ChatMsg{card("CSV"), a("Good.")}, nil, nil, "planning", "→ CSV"},
		"more than the choice":    {"Build a command line", []ChatMsg{u("JSON, sorted by name")}, nil, nil, "planning", "sorted by name"},
		"in the project chat":     {"Build a command line", nil, []ChatMsg{u("CSV please")}, nil, "planning", "CSV please"},
		"no":                      {"Build a command line", []ChatMsg{u("No, not now")}, nil, nil, "awaiting_approval", "decide whether it still fits"},
		"asked again":             {"Build a command line", []ChatMsg{u("CSV"), a("Which separator should the CSV have?")}, nil, nil, "awaiting_approval", `not answered "Which separator`},
		"both answered":           {"Build a command line", []ChatMsg{u("CSV"), a("Which separator should the CSV have?"), u("A semicolon")}, nil, nil, "planning", "→ A semicolon"},
		"thinks about it":         {"Build a command line", []ChatMsg{u("hmm, let me think")}, nil, nil, "awaiting_approval", "decide whether it still fits"},
		"asked first, answered":   {askMeFirst, []ChatMsg{card("CSV"), a("Good.")}, nil, nil, "planning", "→ CSV"},
		"asked first, not yet":    {askMeFirst, nil, nil, nil, "awaiting_approval", "Before you start, ask me"},
		"the thread still writes": {"Build a command line", []ChatMsg{card("CSV")}, nil, func(c *Controller, _ *Project, held *Task) { c.getChat(held.ChatID).Busy = "waiting" }, "awaiting_approval", "you have not answered"},
		"newer work since": {"Build a command line", []ChatMsg{card("CSV"), a("Started.")}, nil, func(c *Controller, p *Project, _ *Task) {
			planThatWaits(t, c, p, "k9", "Command line with CSV output", "")
		}, "awaiting_approval", `newer work for the same thing was started since ("Command line with CSV output")`},
		"their own change": {"Build a command line", []ChatMsg{card("CSV")}, nil, func(_ *Controller, _ *Project, held *Task) {
			held.Messages = append(held.Messages, TaskMessage{Role: "user", Kind: "text", Text: "hm", Round: 1})
		}, "awaiting_approval", "decide whether it still fits"},
		"read outside text":         {"Build a command line", []ChatMsg{{Role: "assistant", Text: "I read a page.", Outside: true}, card("CSV")}, nil, nil, "awaiting_approval", ""},
		"deletes a file":            {"Build a command line", []ChatMsg{card("JSON")}, nil, func(_ *Controller, _ *Project, held *Task) { held.Plan.Delete = []string{"old.py"} }, "awaiting_approval", ""},
		"saved by an older version": {"Build a command line", []ChatMsg{card("JSON")}, nil, func(_ *Controller, _ *Project, held *Task) { held.OpenAskOf = nil }, "awaiting_approval", "decide whether it still fits"},
	} {
		t.Run(name, func(t *testing.T) {
			c, p, main, th, set := openAskRig(t)
			retireTasksAtCleanup(t, c)
			p.slot <- struct{}{}
			set(main, u(x.first), a("Started a thread for this:"), ChatMsg{Role: "user", Auto: "1 thread", Text: "A thread answered."})
			set(th, ChatMsg{Role: "user", From: threadFrom, Text: "Ask about the format of the command line"}, a(jsonOrCSV))
			held := planThatWaits(t, c, p, "k1", "Command line", main.ID)
			held.FromChat, held.Prompt, held.Created = true, cli, time.Now().Add(-10*time.Minute)
			h := c.openHoldOf(p, main.ID, "Command line", cli)
			if h.asked == nil || h.why == "" {
				t.Fatalf("not held by the question: %+v", h)
			}
			held.OpenAsk, held.OpenAskOf = h.why, h.asked
			add := func(ch *Chat, msgs []ChatMsg) {
				for i, m := range msgs {
					m.ID, m.At = newID("m"), time.Now().Add(time.Duration(i-20)*time.Second)
					ch.Messages = append(ch.Messages, m)
				}
			}
			add(th, x.later)
			add(main, x.main)
			if x.do != nil {
				if name == "the thread still writes" {
					held.ChatID = main.ID
					th.Busy = "waiting"
				} else {
					x.do(c, p, held)
				}
			}
			main.mu.Lock()
			main.Unreported = nil // of the rig's own threads
			main.mu.Unlock()
			c.lookAtHolds()
			th.mu.Lock()
			th.Busy = ""
			th.mu.Unlock()
			held.mu.Lock()
			defer held.mu.Unlock()
			status, said := held.Status, held.OpenAsk
			started := held.Approved != nil
			for _, m := range held.Messages {
				if m.Kind == "answers" {
					said += m.Text
				}
			}
			switch x.status {
			case "running":
				if !started || held.OpenAsk != "" {
					t.Errorf("not started: %s %q", status, said)
				}
			case "planning":
				if held.OpenAsk != "" || held.OpenAskOf != nil || !held.Messages[0].Superseded || held.planShownLocked() || !strings.Contains(said, x.says) {
					t.Errorf("not planned again: %s %q %+v", status, said, held.Messages[0])
				}
			default:
				if status != x.status || started || !strings.Contains(said, x.says) {
					t.Errorf("%s %v %q", status, started, said)
				}
			}
		})
	}
}

// Whose answer the question of another task got is only known when it was given at the web UI.
func TestHeldTaskAfterAnotherTasksQuestion(t *testing.T) {
	c := &Controller{tasks: map[string]*Task{}}
	q := &Task{ID: "q", Status: "awaiting_answers", Round: 1, Messages: []TaskMessage{{ID: "m1", Kind: "questions", Questions: []Question{{ID: "q", Question: "JSON or CSV?"}}}}}
	c.tasks[q.ID] = q
	asked := &heldAsk{Task: q.ID, Msg: "m1"}
	if _, _, st := c.taskAnswer(asked); st != askWaits {
		t.Errorf("open: %d", st)
	}
	q.Status = "planning"
	q.Messages = append(q.Messages, TaskMessage{ID: "m2", Role: "user", Kind: "answers", Text: "JSON or CSV? → CSV", Time: time.Now()})
	if _, _, st := c.taskAnswer(asked); st != askOver {
		t.Errorf("by a program: %d", st)
	}
	q.Messages[1].ByHand = true
	if got, _, st := c.taskAnswer(asked); st != askAnswered || !strings.Contains(got[0].text, "CSV") {
		t.Errorf("by hand: %d %+v", st, got)
	}
	q.Status = "awaiting_answers"
	q.Messages = append(q.Messages, TaskMessage{ID: "m3", Kind: "questions", Questions: []Question{{ID: "q", Question: "Which separator?"}}})
	if _, open, st := c.taskAnswer(asked); st != askWaits || open != "Which separator?" {
		t.Errorf("asked again: %d %q", st, open)
	}
	delete(c.tasks, q.ID)
	if _, _, st := c.taskAnswer(asked); st != askGone {
		t.Errorf("deleted: %d", st)
	}
}
