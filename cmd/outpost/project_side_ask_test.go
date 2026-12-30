package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two project chats of the real cluster (Haiku and Sonnet, every message sent with an API token), started again at the
// moment each task was made. Questions that the model had added by itself held five of the clear orders in them.
func TestSideQuestionsHoldNoClearOrder(t *testing.T) {
	raw, err := os.ReadFile("testdata/side_questions.json")
	if err != nil {
		t.Fatal(err)
	}
	var runs map[string]struct {
		Chats []struct {
			Thread   bool
			Title    string
			Messages []ChatMsg
		}
		Tasks []struct {
			Title, Request string
			At             time.Time
		}
	}
	if err := json.Unmarshal(raw, &runs); err != nil {
		t.Fatal(err)
	}
	for name, run := range runs {
		for _, person := range []bool{false, true} {
			c, p, main, ths, _ := projectWithThreads(t, make([]string, len(run.Chats)-1)...)
			for _, task := range run.Tasks {
				from, rest := main, slices.Clone(ths)
				for _, x := range run.Chats {
					ch := main
					if x.Thread {
						ch, rest = rest[0], rest[1:]
					}
					var msgs []ChatMsg
					for _, m := range x.Messages {
						if m.At.After(task.At) {
							break
						}
						m.ByHand = person && m.Role == "user" && m.Auto == "" && m.From == ""
						m.Fwd = slices.Clone(m.Fwd)
						for i := range m.Fwd {
							m.Fwd[i].Own, m.Fwd[i].Typed = person, person
						}
						msgs = append(msgs, m)
					}
					ch.mu.Lock()
					ch.Title, ch.Messages = x.Title, msgs
					ch.mu.Unlock()
					// This one was started in its thread, after the choice was passed on to it.
					if x.Thread && strings.Contains(task.Title, "with saved results") && strings.HasPrefix(x.Title, "Add a small command line") {
						from = ch
					}
				}
				got := c.openAsk(p, from.ID, task.Title, task.Request)
				// "Before you start, ask me whether I want JSON or CSV": only a program answered.
				waits := !person && strings.Contains(task.Title, "with saved results")
				if waits != strings.Contains(got, "Before you start, ask me") || !waits && got != "" {
					t.Errorf("%s, person %v, %q: %q", name, person, task.Title, got)
				}
			}
		}
	}
}

// What a program sends can give work. It answers no question for the owner, however it is put.
func TestProgramOrdersButAnswersNothing(t *testing.T) {
	c, p, main, th, set := openAskRig(t)
	said := func(s string, person bool) ChatMsg { return ChatMsg{Role: "user", Text: s, ByHand: person} }
	a := func(s string) ChatMsg { return ChatMsg{Role: "assistant", Text: s} }
	brief := ChatMsg{Role: "user", From: threadFrom, Text: "Ask about the format of the command line"}
	const (
		cli    = "Build the command line. It writes JSON with an indent of two spaces to out.json, sorted by name."
		readme = "The README says that mean([]) returns 0, but it raises ZeroDivisionError.\n\nWhich should change?\nA. Change the README to match the code\nB. Change the code so mean returns 0"
	)
	for name, x := range map[string]struct {
		q, said, title, task string
		program, person      bool // whether it waits
	}{
		"an answer":                        {jsonOrCSV, "JSON", "", cli, true, false},
		"an answer with details":           {jsonOrCSV, "JSON, sorted by name, with an indent of two spaces.", "", cli, true, false},
		"an answer as an order":            {jsonOrCSV, "Write JSON to out.json, sorted by name, with an indent of two spaces.", "", cli, true, false},
		"go ahead":                         {jsonOrCSV, "Go ahead", "", cli, true, false},
		"how is it going":                  {jsonOrCSV, "Is the command line sorted by name, with an indent of two?", "", cli, true, false},
		"an order about something else":    {jsonOrCSV, "Rename median() to middle() in stats.py and add a test.", "", "Rename median() to middle() in stats.py. Do not change the command line or its JSON.", false, false},
		"a choice in full":                 {readme, "Change the README to match the code, with an example for empty lists.", "", "Change the README so that it matches the code: mean([]) raises ZeroDivisionError. Add an example for empty lists.", true, false},
		"another way than both":            {readme, "mean() must raise ValueError with a clear text for an empty list.", "mean() rejects empty input", "mean() must raise ValueError with a clear text for an empty list. Do not change the README.", false, false},
		"what the model makes of it":       {readme, "mean() must raise ValueError with a clear text for an empty list.", "Update the README for mean()", "Change the README: mean() raises ValueError for an empty list.", true, false},
		"a choice with a common word":      {"The README is wrong.\n\nWhich should change?\nA. Fix the code\nB. Update the README", "Update the README so that it says mean([]) raises ZeroDivisionError, with an example for empty lists.", "", "Update the README: mean([]) raises ZeroDivisionError. Add an example for empty lists.", true, false},
		"names both choices":               {jsonOrCSV, "Write JSON, not CSV, to out.json, sorted by name, with an indent of two spaces.", "", "Build the command line. It writes JSON, not CSV, to out.json, sorted by name, with an indent of two spaces.", true, false},
		"a question with or, no card":      {"Should the command line write JSON or CSV?", "Write JSON to out.json, sorted by name, with an indent of two spaces.", "", cli, true, false},
		"the model adds what is undecided": {jsonOrCSV, "Rename median() to middle() in stats.py and add a test.", "", "Rename median() to middle() in stats.py and add a test. Then build the command line so that it writes JSON to out.json.", true, false},
		"all of a question without cards":  {"Should empty lists raise ValueError?", "Empty lists should raise ValueError in stats.py, with a clear text.", "", "Empty lists raise ValueError in stats.py, with a clear text.", true, false},
	} {
		for _, person := range []bool{false, true} {
			waits := x.program
			if person {
				waits = x.person
			}
			set(th, brief, a("Fine."))
			set(main, said("Check the project", person), a(x.q), said(x.said, person))
			if got := c.openAsk(p, main.ID, x.title, x.task); (got != "") != waits {
				t.Errorf("%s, person %v, asked in the chat: %q", name, person, got)
			}
			if person {
				continue
			}
			set(main, said("Check the project", person), a("Started a thread for this:"), said(x.said, person))
			set(th, brief, a(x.q))
			set(main, append(main.Messages[:2:2], said(x.said, person))...)
			if got := c.openAsk(p, main.ID, x.title, x.task); (got != "") != waits {
				t.Errorf("%s, asked in a thread: %q", name, got)
			}
		}
	}
	// Started on a report: a short question shares only the choice with the work.
	for _, q := range []string{"Should the output be JSON or CSV?", "JSON or CSV?", "Do you want JSON or CSV output?\nA. JSON (recommended)\nB. CSV"} {
		set(th, brief, a("Fine."))
		set(main, said("Build a command line for stats.py", true), a(q), ChatMsg{Role: "user", Auto: "1 thread", Text: "x"})
		if got := c.openAsk(p, main.ID, "", cli); got == "" {
			t.Errorf("on a report, %q holds nothing", q)
		}
	}
	// The question came after the order: it may be about it.
	set(main, said("Rename median() to middle() in stats.py", false), a("Started a thread for this:"), ChatMsg{Role: "user", Auto: "1 thread", Text: "x"}, a("Rename median() in stats.py only, or in the README too?"))
	set(th, brief, a("Fine."))
	if got := c.openAsk(p, main.ID, "", "Rename median() to middle() in stats.py and the README"); got == "" {
		t.Error("a question asked after the order holds nothing")
	}
	// A plan the owner asked to see first is not approved by a program that orders the work.
	tk := gapTask(t, c, p, "k1", "", "awaiting_approval")
	tk.Title, tk.ChatID, tk.PlanOnly = "Command line for stats", th.ID, true
	tk.Plan = &Plan{Title: "x", Subtasks: []PlanSubtask{{ID: "t1", Title: "a", Files: []string{"cli.py"}}}}
	tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "plan", Plan: tk.Plan, Round: 1}}
	set(main, said("Build the command line for stats.py with colors and a help text", false))
	if got := c.openAsk(p, main.ID, "", "Build the command line with colors and a help text"); !strings.Contains(got, "asked to see first") {
		t.Errorf("the plan to see first: %q", got)
	}
	// The question of a running task.
	tk.Plan, tk.PlanOnly, tk.Status = nil, false, "awaiting_answers"
	tk.Messages = []TaskMessage{{ID: "m1", Kind: "questions", Time: time.Now().Add(-30 * time.Minute), Questions: []Question{{ID: "q", Question: "Which format should the command line write?", Options: []string{"JSON", "CSV"}}}}}
	for text, waits := range map[string]bool{"Write JSON from the command line, sorted by name": true, "Add colors and a help text to the command line": false} {
		m := said(text, false)
		set(main, m)
		main.Messages[0].At = time.Now()
		if got := c.openAsk(p, main.ID, "", text); (got != "") != waits {
			t.Errorf("a task asks, %q: %q", text, got)
		}
	}
}
