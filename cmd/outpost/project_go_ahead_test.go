package main

import (
	"strings"
	"testing"
	"time"
)

const planCLI = "Plan a command line for stats.py that prints the median of a file. Don't build it yet."

func TestAskAgainForWorkLeftInTheChat(t *testing.T) {
	c, p, main, _, set := openAskRig(t)
	retireTasksAtCleanup(t, c)
	t.Cleanup(func() { waitThreadsIdle(t, c) })
	p.slot <- struct{}{}
	u := func(s string) ChatMsg { return ChatMsg{Role: "user", Text: s, ByHand: true} }
	a := func(s string) ChatMsg { return ChatMsg{Role: "assistant", Text: s} }
	prose := "Here is the plan:\n1. Add cli.py\n2. Read the file"
	for name, x := range map[string]struct {
		msgs   []ChatMsg
		answer string
		prompt string
		starts string // in the block that Outpost writes itself, "" for none
	}{
		"a plan in the chat only":        {[]ChatMsg{u(planCLI)}, prose, planTaskAgain, "Plan only\nPlan a command line"},
		"a plan that leans on the chat":  {[]ChatMsg{u("Make a plan for that")}, prose, planTaskAgain, ""},
		"a question about it first":      {[]ChatMsg{u(planCLI)}, "JSON or CSV?", "", ""},
		"told how, not planned":          {[]ChatMsg{u("Tell me how you would do it. Don't change anything.")}, prose, "", ""},
		"a plan that has a block":        {[]ChatMsg{u(planCLI)}, "Sure.\n[start task]\nPlan only\nA command line for stats.py\n[/start task]", "", ""},
		"go ahead, one more question":    {[]ChatMsg{u(planCLI), a(prose + "\n\nJSON or CSV output?"), u("JSON, and sort the keys. Go ahead.")}, "Should it have colors?", goAheadAgain, "Plan a command line for stats.py"},
		"go ahead, something came since": {[]ChatMsg{u(planCLI), {Role: "assistant", Text: "Started.", Threads: []string{"x"}}, u("Go ahead")}, "Which one?", goAheadAgain, ""},
		"go ahead with nothing planned":  {[]ChatMsg{u("Merge PR 12"), a("Sure?"), u("Go ahead")}, "Squash it?", goAheadAgain, ""},
		"go ahead, done by a tool":       {[]ChatMsg{u("Merge PR 12"), a("Sure?"), u("Go ahead")}, "Merged.", "", ""},
		"don't go ahead":                 {[]ChatMsg{u(planCLI), a("JSON or CSV?"), u("JSON, but don't go ahead yet")}, "Colors?", "", ""},
		"asks whether it was built":      {[]ChatMsg{u(planCLI), a(prose), u("Did you build it?")}, "No, shall I?", "", ""},
		"go ahead with something else":   {[]ChatMsg{u(planCLI), a(prose), u("Should PR 12 be merged?"), a("Want me to merge it?"), u("Go ahead")}, "Squash?", goAheadAgain, ""},
		"shown the plan that waits":      {[]ChatMsg{u("Show me the plan for the command line")}, prose, "", ""},
		"plain talk":                     {[]ChatMsg{u("What does stats.py do?")}, "It adds numbers.", "", ""},
	} {
		set(main, x.msgs...)
		next := c.askAgain(main.ID, x.answer)
		if next == nil {
			if x.prompt != "" {
				t.Errorf("%s: not asked again", name)
			}
			continue
		}
		text, note := next.own(x.answer, "still nothing")
		if next.prompt != x.prompt || (note != "") != (x.starts != "") || !strings.Contains(text, x.starts) || (note == "") != (text == x.answer) {
			t.Errorf("%s: %q\n%q\n%q", name, next.prompt, text, note)
		}
	}
	// What the second one starts: a plan that waits, or the work with what they answered.
	set(main, u(planCLI))
	text, _ := c.askAgain(main.ID, prose).own(prose, "no")
	m := c.projectBlocks(p, main.ID, text, offerScope{project: p}, false)
	if len(m.Threads) != 1 || !strings.Contains(m.Text, "Add cli.py") {
		t.Fatalf("%+v", m)
	}
	if tk := threadTask(t, c, m.Threads[0]); !tk.PlanOnly || tk.PlanMarked {
		t.Errorf("the plan does not wait: %+v", tk)
	}
	set(main, u(planCLI), a("JSON or CSV output?"), u("JSON, and sort the keys. Go ahead."))
	text, _ = c.askAgain(main.ID, "Colors?").own("Colors?", "no")
	m = c.projectBlocks(p, main.ID, text, offerScope{project: p}, false)
	if len(m.Threads) != 1 || strings.Contains(m.Text, "Colors?") {
		t.Fatalf("%+v", m)
	}
	tk := threadTask(t, c, m.Threads[0])
	if tk.PlanOnly || tk.OpenAsk != "" || !strings.Contains(tk.Prompt, "sort the keys") || !strings.Contains(tk.Prompt, "JSON or CSV output?") {
		t.Errorf("%v %q\n%s", tk.PlanOnly, tk.OpenAsk, tk.Prompt)
	}
}

// "Approved by you" about three plans that nobody had approved.
func TestMadeUpApprovalIsCorrected(t *testing.T) {
	c, p, main, _, set := openAskRig(t)
	set(main, ChatMsg{Role: "user", Text: "Where do we stand?", ByHand: true})
	planThatWaits(t, c, p, "k1", "mean", main.ID)
	done := planThatWaits(t, c, p, "k2", "median", main.ID)
	now := time.Now()
	done.Status, done.Approved = "done", &now
	said := c.projectBlocks(p, main.ID, "mean was approved by you but not run.", offerScope{project: p}, false).Text
	if !strings.HasPrefix(said, `**Not approved by you yet:** "mean". Such`) || strings.Contains(said, `"median"`) {
		t.Errorf("%q", said)
	}
	if s := c.projectBlocks(p, main.ID, "mean waits for you.", offerScope{project: p}, false).Text; s != "mean waits for you." {
		t.Errorf("%q", s)
	}
	if s := c.projectState(p, ""); !strings.Contains(s, "NOT approved") {
		t.Error(s)
	}
	c.getTask("k1").HoldReason = taintedHold // read outside text: counted, not quoted
	if s := c.notApprovedNote(p, "", "all approved"); strings.Contains(s, "mean") || !strings.Contains(s, "1 plan") {
		t.Errorf("%q", s)
	}
	c.getTask("k1").Status = "running"
	if s := c.notApprovedNote(p, "", "all approved"); s != "" {
		t.Errorf("%q", s)
	}
}
