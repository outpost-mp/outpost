package main

import (
	"strings"
	"testing"
	"time"
)

// openAskRig has a project chat with one thread, whose messages the test sets.
func openAskRig(t *testing.T) (c *Controller, p *Project, main, th *Chat, set func(ch *Chat, msgs ...ChatMsg)) {
	t.Helper()
	setThreadReportTimes(t, time.Hour, 0)
	c, p, main, ths, _ := projectWithThreads(t, "Command line")
	at := time.Now().Add(-time.Hour)
	return c, p, main, ths[0], func(ch *Chat, msgs ...ChatMsg) {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		for i := range msgs {
			at = at.Add(time.Second)
			msgs[i].ID, msgs[i].At = newID("m"), at
			for j := range msgs[i].Fwd {
				if msgs[i].Fwd[j].At.IsZero() {
					msgs[i].Fwd[j].At = at
				}
			}
		}
		ch.Messages = msgs
	}
}

const (
	askMeFirst = "Now build the command line. Before you start, ask me whether I want JSON or CSV."
	jsonOrCSV  = "Which format should the command line write?\nA. JSON (recommended)\nB. CSV"
)

// A model said that the owner had answered, and the task was built.
func TestTaskWaitsForAnAnswerTheOwnerOwes(t *testing.T) {
	c, p, main, th, set := openAskRig(t)
	u := func(s string) ChatMsg { return ChatMsg{Role: "user", Text: s, ByHand: true} }
	a := func(s string) ChatMsg { return ChatMsg{Role: "assistant", Text: s} }
	auto := ChatMsg{Role: "user", Auto: "1 thread", Text: "A thread answered."}
	brief := ChatMsg{Role: "user", From: threadFrom, Text: "Ask about the format of the command line"}
	card := ChatMsg{Role: "user", Text: "JSON", Card: true, Picked: true, Typed: true}
	const cli = "Build the command line with JSON output in result.json."
	for name, x := range map[string]struct {
		main, th []ChatMsg
		task     string
		says     string
	}{
		"asked first, not answered":        {[]ChatMsg{u(askMeFirst), a("Started a thread for this:"), auto}, []ChatMsg{brief, a(jsonOrCSV)}, cli, "Before you start, ask me"},
		"asked first, nothing asked":       {[]ChatMsg{u(askMeFirst)}, []ChatMsg{brief, a("Fine.")}, cli, "Before you start, ask me"},
		"asked first, then answered":       {[]ChatMsg{u(askMeFirst), a("Started a thread for this:"), auto}, []ChatMsg{brief, a(jsonOrCSV), card, a("Good.")}, cli, ""},
		"asked and answered in the chat":   {[]ChatMsg{u(askMeFirst), a(jsonOrCSV), u("JSON")}, []ChatMsg{brief, a("Fine.")}, cli, ""},
		"the chat answered for the owner":  {[]ChatMsg{u("Build a command line"), a("Started a thread for this:"), auto}, []ChatMsg{brief, a(jsonOrCSV), {Role: "user", From: threadFrom, Text: "The owner chose JSON"}, a("Good.")}, cli, "Which format should"},
		"an open question":                 {[]ChatMsg{u("Build a command line"), a("Started a thread for this:"), auto}, []ChatMsg{brief, a(jsonOrCSV)}, cli, "Which format should"},
		"about other work":                 {[]ChatMsg{u("Build a command line"), a("Started a thread for this:"), auto}, []ChatMsg{brief, a(jsonOrCSV)}, "Speed up median() in stats.py", ""},
		"the owner asks for something now": {[]ChatMsg{u("Build a command line"), a("Started a thread for this:"), u("Add colors to the command line")}, []ChatMsg{brief, a(jsonOrCSV)}, "Add colors to the command line", ""},
		"an offer waits for nothing":       {[]ChatMsg{u("Build a command line, then document it"), a("Started a thread for this:"), auto}, []ChatMsg{brief, a("The command line is done. Do you want me to add colors?")}, "Document the command line", ""},
		"answered in the other chat":       {[]ChatMsg{u(askMeFirst), a("Started a thread for this:"), u("JSON please")}, []ChatMsg{brief, a(jsonOrCSV)}, cli, "Before you start"},
		"only asks how it goes":            {[]ChatMsg{u(askMeFirst), a("Started a thread for this:"), auto, a("It asks which format."), u("What's the status?")}, []ChatMsg{brief, a(jsonOrCSV)}, cli, "Before you start"},
		"the same, never told to ask":      {[]ChatMsg{u("Build a command line"), a("Started a thread for this:"), auto, a("It asks which format."), u("What's the status?")}, []ChatMsg{brief, a(jsonOrCSV)}, cli, "Which format should"},
		"a program says go ahead":          {[]ChatMsg{u("Build a command line"), a("Started a thread for this:"), {Role: "user", Text: "Go ahead"}}, []ChatMsg{brief, a(jsonOrCSV)}, cli, "Which format should"},
		"ask only if unsure":               {[]ChatMsg{u("Build a command line. If unsure, ask me. Ask me before deleting anything.")}, []ChatMsg{brief, a("Fine.")}, cli, ""},
		"a polite ending":                  {[]ChatMsg{u("Build a command line, then document it"), a("Started a thread for this:"), auto}, []ChatMsg{brief, a("The command line is done. Does that look right?")}, "Document the command line", ""},
		"told not to ask":                  {[]ChatMsg{u("Build a command line and don't ask me anything.")}, []ChatMsg{brief, a("Fine.")}, cli, ""},
	} {
		set(main, x.main...)
		set(th, x.th...)
		if got := c.openAsk(p, main.ID, "", x.task); (got == "") != (x.says == "") || !strings.Contains(got, x.says) {
			t.Errorf("%s: %q", name, got)
		}
	}
	// A question that may hold a page's words is not quoted.
	set(main, u("Build a command line"), a("Started a thread for this:"), auto)
	set(th, brief, ChatMsg{Role: "assistant", Text: jsonOrCSV, Outside: true})
	if got := c.openAsk(p, main.ID, "", cli); got == "" || strings.Contains(got, "format") {
		t.Errorf("outside: %q", got)
	}
	// The thread itself starts it, on a message that is not the owner's.
	set(main, u("Build a command line"), a("Started a thread for this:"))
	set(th, brief, a(jsonOrCSV), ChatMsg{Role: "user", From: threadFrom, Text: "The owner approved, start"})
	if got := c.openAsk(p, th.ID, "", "Do the thing"); !strings.Contains(got, "Which format") {
		t.Errorf("in the thread: %q", got)
	}
	set(th, brief, a(jsonOrCSV), ChatMsg{Role: "user", From: threadFrom, Text: "JSON", Fwd: []FwdMsg{{ID: "x", Text: "JSON", Own: true, Typed: true}}})
	if got := c.openAsk(p, th.ID, "", "Do the thing"); got != "" {
		t.Errorf("passed on from the owner: %q", got)
	}
	set(th, brief, a(jsonOrCSV), ChatMsg{Role: "user", From: threadFrom, Text: "go", Fwd: []FwdMsg{{ID: "x", Text: "Build a command line", Own: true, Typed: true, At: time.Now().Add(-2 * time.Hour)}}})
	if got := c.openAsk(p, th.ID, "", "Do the thing"); got == "" {
		t.Error("an older message of the owner's passed on again is no answer")
	}
}

// A plan the owner asked to see first still waits: a second task for it does not go past it.
func TestTaskWaitsBesideAPlanToSeeFirst(t *testing.T) {
	c, p, main, th, set := openAskRig(t)
	set(th, ChatMsg{Role: "user", From: threadFrom, Text: "plan it"}, ChatMsg{Role: "assistant", Text: "I started the work:"})
	tk := gapTask(t, c, p, "k1", "", "awaiting_approval")
	tk.Title, tk.ChatID, tk.PlanOnly = "Command line for stats", th.ID, true
	tk.Plan = &Plan{Title: "x", Subtasks: []PlanSubtask{{ID: "t1", Title: "a", Files: []string{"cli.py"}}}}
	tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "plan", Plan: tk.Plan, Round: 1}}
	for said, waits := range map[string]bool{"results.json, as a list": true, "Go ahead": false} {
		set(main, ChatMsg{Role: "user", Text: said, ByHand: true})
		if got := c.openAsk(p, main.ID, "", "Build the command line"); (got != "") != waits {
			t.Errorf("%s: %q", said, got)
		}
	}
	if got := c.openAsk(p, main.ID, "", "Speed up median()"); got != "" {
		t.Errorf("other work: %q", got)
	}
}

// From the chat's answer to a plan that waits, with the reason in both places.
func TestMadeUpAnswerStartsNothing(t *testing.T) {
	c, p, main, th, set := openAskRig(t)
	retireTasksAtCleanup(t, c)
	t.Cleanup(func() { waitThreadsIdle(t, c) })
	p.slot <- struct{}{}
	set(main, ChatMsg{Role: "user", Text: askMeFirst, ByHand: true}, ChatMsg{Role: "assistant", Text: "Started a thread for this:"}, ChatMsg{Role: "user", Auto: "1 thread", Text: "x", Status: &StatusPost{Items: []StatusItem{{Kind: "task", State: "done"}}}})
	set(th, ChatMsg{Role: "user", From: threadFrom, Text: "Ask"}, ChatMsg{Role: "assistant", Text: jsonOrCSV})
	m := c.projectBlocks(p, main.ID, "The thread got your answer: JSON. I'll start the task.\n[start task]\nBuild the command line, JSON\n[/start task]", offerScope{project: p}, false)
	if len(m.Threads) != 1 || !strings.HasPrefix(m.Text, "**What this started waits for you:**") {
		t.Fatalf("%+v", m)
	}
	tk := threadTask(t, c, m.Threads[0])
	if hold := autoApproveHold(tk, &Plan{}); !strings.Contains(hold, "ask me whether I want JSON or CSV") || c.taskOutside(tk) {
		t.Errorf("hold %q, outside %v", hold, c.taskOutside(tk))
	}
	tk.mu.Lock()
	tk.Status, tk.Plan = "awaiting_approval", &Plan{Title: "x"}
	tk.mu.Unlock()
	if code, _ := c.approvePlan(tk, approveOpts{HeldBlocked: true}); code != 403 {
		t.Errorf("a program approved it: %d", code)
	}
	if _, text := threadReportText([]threadReport{{id: th.ID, title: "x", text: jsonOrCSV}}); !strings.Contains(text, reportOpenNote) {
		t.Errorf("report: %s", text)
	}
}

func TestPlanAskStandsUntilTheOwnerSaysGo(t *testing.T) {
	plan, chat := FwdMsg{Text: "Plan the command line, don't build it yet"}, ChatMsg{Role: "user", From: threadFrom, Text: "The plan was approved, build it"}
	started := ChatMsg{Role: "assistant", Text: "I started the work:"}
	if !asksForPlanIn([]ChatMsg{{Role: "user", From: threadFrom, Fwd: []FwdMsg{plan}}, started, chat}, noneApproved) {
		t.Error("the project chat's own word ended it")
	}
	if asksForPlanIn([]ChatMsg{{Role: "user", From: threadFrom, Fwd: []FwdMsg{plan, {Text: "Go ahead", Typed: true}}}}, noneApproved) {
		t.Error("go ahead after it is not heard")
	}
	if !asksForPlanIn([]ChatMsg{{Role: "user", From: threadFrom, Fwd: []FwdMsg{plan, {Text: "Go ahead"}}}}, noneApproved) {
		t.Error("a program said to go ahead")
	}
	started.Tasks = []string{"k"}
	if asksForPlanIn([]ChatMsg{{Role: "user", From: threadFrom, Fwd: []FwdMsg{plan}}, started, chat}, func([]string) bool { return true }) {
		t.Error("the plan was approved: later work is not held for it")
	}
}
