package main

import (
	"context"
	"strings"
	"testing"
)

// asked puts a question with choices in the chat as an answer, and clicks one of them.
func clickOn(t *testing.T, c *Controller, p *Project, ch *Chat, question, choice string) {
	t.Helper()
	m := ChatMsg{ID: newID("m"), Role: "assistant", Text: question, Acts: c.askActs(context.Background(), p, "u1", ch.ID, question)}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	ch.Messages = append(ch.Messages, m)
	ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "user", Text: choice, Order: ch.orderedLocked(m.ID, choice)})
}

func TestClickMerges(t *testing.T) {
	c, p, ch, s := pullFixture(t)
	const q = "It is ready. What now?\nA. Merge #1 into main (recommended): tidies up the docs\nB. Wait: nothing happens"
	acts := c.askActs(context.Background(), p, "u1", ch.ID, q)
	if len(acts) != 1 || acts[0].Option != 0 || !strings.Contains(acts[0].Does, "Merges #1") || !strings.Contains(acts[0].Does, "into main") || !strings.Contains(acts[0].Does, "all passed") {
		t.Fatalf("what the choice does: %+v", acts)
	}
	clickOn(t, c, p, ch, q, "Merge #1 into main")
	msg, ok := c.clickAtOnce(context.Background(), p, ch)
	if !ok || !strings.Contains(msg.Text, "Merged pull request #1") || !strings.Contains(msg.Text, "on your click") || s.merged() != 1 {
		t.Fatalf("a click merges: %v %+v", ok, msg)
	}
	// The same click does it once: written again, the card asks.
	card := answerCardWith(t, c, ch, "no", nil)
	if msg, _ = c.clickAtOnce(context.Background(), p, ch); <-card == "no card" || s.merged() != 1 || !strings.Contains(msg.Text, "Not done") {
		t.Fatalf("twice: %+v", msg)
	}
	// Checks that are not green by the time of the click ask with the card.
	clickOn(t, c, p, ch, q, "Merge #1 into main")
	s.set(func() { s.conclusion = "failure" })
	card = answerCardWith(t, c, ch, "no", nil)
	if c.clickAtOnce(context.Background(), p, ch); <-card == "no card" || s.merged() != 1 {
		t.Fatal("red checks must ask")
	}
	s.set(func() { s.conclusion = "success" })
	// The other choice, a typed answer and a click on an older question allow nothing.
	clickOn(t, c, p, ch, q, "Wait")
	if _, ok := c.clickAtOnce(context.Background(), p, ch); ok {
		t.Fatal("the other choice")
	}
	say(ch, "Merge #1 into main")
	if _, ok := c.clickAtOnce(context.Background(), p, ch); ok {
		t.Fatal("typed words are no click")
	}
	ch.mu.Lock()
	for _, m := range ch.Messages {
		if len(m.Acts) > 0 && ch.orderedLocked(m.ID, "Merge #1 into main") != nil {
			t.Error("an answered question must allow nothing")
		}
	}
	ch.mu.Unlock()
}

// Only a choice that says what it does, about a pull request it can be, gets an act.
func TestClickActsAreStrict(t *testing.T) {
	c, p, ch, _ := pullFixture(t)
	for _, choice := range []string{"Merge #3", "Merge #1 into release", "Merge it", "Carry on: merges #1", "Tidy up the docs", "Merge #1 and delete the rest", "Merge #1 and #3"} {
		if got := c.askActs(context.Background(), p, "u1", ch.ID, "What now?\nA. "+choice+"\nB. Wait"); len(got) != 0 {
			t.Errorf("%q: %+v", choice, got)
		}
	}
	if got := c.askActs(context.Background(), p, "u1", ch.ID, "What now?\nA. Merge #1 and #2\nB. Wait"); len(got) != 2 {
		t.Errorf("two at once: %+v", got)
	}
	if got := c.askActs(context.Background(), p, "u2", ch.ID, "What now?\nA. Merge #1\nB. Wait"); got != nil {
		t.Errorf("another person: %+v", got)
	}
}

func TestClickStartsWorkflow(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	const q = "Which run?\nA. Run lab.yml on main stage=smoke: a quick look\nB. Run lab.yml on main stage=\"x y\"\nC. None"
	acts := c.askActs(context.Background(), p, "u1", ch.ID, q)
	if len(acts) != 1 || acts[0].Does != `Starts lab.yml on lab-gitea, branch main, with "stage" = "smoke". Outpost cannot undo it.` {
		t.Fatalf("%+v", acts)
	}
	if strings.Contains(acts[0].Key+acts[0].Does, "gitea-secret") {
		t.Fatal("the token")
	}
	clickOn(t, c, p, ch, q, "Run lab.yml on main stage=smoke")
	if msg, ok := c.clickAtOnce(context.Background(), p, ch); !ok || !strings.Contains(msg.Text, "Started lab.yml") || len(s.started) != 1 {
		t.Fatalf("%v %+v", ok, msg)
	}
	// A workflow file that was edited since the question asks with the card.
	clickOn(t, c, p, ch, q, "Run lab.yml on main stage=smoke")
	s.mu.Lock()
	s.file = "b246IHB1c2gK"
	s.mu.Unlock()
	card := answerCardWith(t, c, ch, "no", nil)
	if c.clickAtOnce(context.Background(), p, ch); <-card == "no card" || len(s.started) != 1 {
		t.Fatal("a changed file must ask")
	}
}

func TestAsksForPlan(t *testing.T) {
	for text, want := range map[string]bool{
		"Plan the export page": true, "Can you plan how we add dark mode?": true, "Make a plan for the login page": true, "just a plan please": true,
		"I need an implementation plan for backups": true, "Add dark mode, but don't build it yet": true, "write me a short plan": true, "Plan it first, then build it, but do not start it yet": true,
		"Build the export page": false, "Implement the plan in docs/plan.md": false, "Fix the floor plan viewer": false, "Follow the plan and build it": false,
		"Don't build it.": true, "Don't write any code": true, "don't change anything yet": true, "Do not change any files yet": true, "Tell me how you would do it. Don't change anything.": true,
		"Make a plan and then build it, but don't start until I approve": true, "Plan it and then build it, but don't start.": true, "Don't build it without my approval": true,
		"Don't build the export page yet": true, "Don't start the task yet": true, "Don't change any files, just tell me how you would do it": true,
		"Describe how you'd do it without changing any files": true, "Don't start anything.": true, "Don't build it (yet)": true, "**Don't build it**": true,
		"Don't write any code or change files": true, "Don't do any work yet": true, "Don't build this one yet": true, "Don't change the files yet": true,
		"Don't change the README": false, "Rename the button, but don't change the color": false, "Add median. Check the README without changing it.": false,
		"Don't write any tests": false, "Check the parser, don't change the code.": false, "Don't change anything else": false,
		"Plan and build the export page": false, "What does the plan say?": false, "Make a plan and then build it": false, "Delete the plan file": false,
	} {
		if got := asksForPlan(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	if body, ok := planOnly("**Plan only**\nAdd a page."); !ok || body != "Add a page." {
		t.Errorf("mark: %q %v", body, ok)
	}
	if hold := autoApproveHold(&Task{Planner: "node:n1", PlanOnly: true}, &Plan{}); hold != planOnlyHold {
		t.Errorf("hold: %q", hold)
	}
	for _, tk := range []*Task{{Planner: "claude"}, {Planner: "claude", AfterPlan: "auto"}} {
		if hold := autoApproveHold(tk, &Plan{}); hold != "" {
			t.Errorf("a paid plan starts too, within its cap: %q", hold)
		}
		if hold := autoApproveHold(tk, &Plan{Delete: []string{"a"}}); hold == "" {
			t.Error("one that deletes files waits")
		}
	}
	if hold := autoApproveHold(&Task{Planner: "node:n1", KnownAnswered: true}, &Plan{}); hold != "" {
		t.Errorf("a plan the project chat asked for starts: %q", hold)
	}
}

func TestPlannerFollowsTheChoice(t *testing.T) {
	c, _, main, _, _ := projectWithThreads(t)
	for pref, want := range map[string]string{chatPlanner: "", chatCloudPref + "openrouter": "", "auto": "auto", chatModelPref + "m": "auto", "n": "node:n", "gone": "auto"} {
		main.mu.Lock()
		main.answerNode = pref
		main.mu.Unlock()
		if got := c.plannerOfChoice(main.ID); got != want {
			t.Errorf("%s: %q", pref, got)
		}
	}
}

// An answer to a question belongs to the request before it.
func TestPlanAskedForBeforeAQuestion(t *testing.T) {
	u := func(s string) ChatMsg { return ChatMsg{Role: "user", Text: s} }
	a := func(s string) ChatMsg { return ChatMsg{Role: "assistant", Text: s} }
	for name, x := range map[string]struct {
		msgs []ChatMsg
		want bool
	}{
		"answer to a question":  {[]ChatMsg{u("Just plan the move, don't build it"), a("Which store?"), u("Postgres")}, true},
		"after a report":        {[]ChatMsg{u("Just plan the move"), a("Looking."), {Role: "user", Auto: "report", Text: "done"}}, true},
		"go ahead":              {[]ChatMsg{u("Just plan the move"), a("Shall I build it?"), u("Yes, build it")}, false},
		"another request":       {[]ChatMsg{u("Just plan the move"), a("The plan waits."), u("Add a footer")}, false},
		"passed on to a thread": {[]ChatMsg{{Role: "user", From: "project chat", Fwd: []FwdMsg{{Text: "Just plan the move"}}}, a("Which store?"), u("Postgres")}, true},
		"new brief in a thread": {[]ChatMsg{u("Just plan the move"), a("Which?"), {Role: "user", From: "project chat", Fwd: []FwdMsg{{Text: "Add a footer"}}}}, false},
	} {
		if got := asksForPlanIn(x.msgs, noneApproved); got != x.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func noneApproved([]string) bool { return false }

// A local model marked "Add median()" as "Plan only", and the task waited for a click nobody expected.
func TestOnlyTheModelSaysPlanFirst(t *testing.T) {
	for text, may := range map[string]bool{
		"Add median() to stats.py with tests": false, "Now add mean() and mode() to stats.py.": false, "Fix the typo in the README": false,
		"Add median(), but show me how first": true, "Let me see what you would change in stats.py": true, "What would the change to stats.py look like?": true,
		"Werk das bitte aus, aber noch nichts umsetzen": true, "Voeg median toe aan stats.py, maar bouw nog niets": true, "Ajoute median, mais ne code rien": true,
		"Añade median a stats.py": true, "median を追加して": true, "Update de README": true,
		"Add median() to stats.py and run it by me": true, "Walk me through the changes to stats.py": true, "Give a preview of the change to stats.py": true,
		"Voeg add() toe aan stats.py, toon vooraf de wijziging": true, "Add median() to stats.py. Which files does that change?": true, "Prepare a proposal for stats.py": true,
	} {
		if got := mayWantPlan(text); got != may {
			t.Errorf("%q: %v", text, got)
		}
	}
	c, p, main, _, set := openAskRig(t)
	retireTasksAtCleanup(t, c)
	t.Cleanup(func() { waitThreadsIdle(t, c) })
	p.slot <- struct{}{}
	for text, x := range map[string]struct {
		only bool
		why  string
	}{
		"Add median() to stats.py with tests":     {false, ""},
		"Voeg median toe, maar bouw nog niets":    {true, planMarkedHold},
		"Plan median() for stats.py, don't build": {true, planOnlyHold},
	} {
		set(main, ChatMsg{Role: "user", Text: text, ByHand: true})
		m := c.projectBlocks(p, main.ID, "I'll do it.\n[start task]\nPlan only\nAdd median() to stats.py\n[/start task]", offerScope{project: p}, false)
		if len(m.Threads) != 1 {
			t.Fatalf("%s: %+v", text, m)
		}
		tk := threadTask(t, c, m.Threads[0])
		tk.mu.Lock()
		if tk.PlanOnly != x.only || autoApproveHold(tk, &Plan{}) != x.why || strings.Contains(tk.Prompt, "Plan only") {
			t.Errorf("%s: %v %q %q", text, tk.PlanOnly, autoApproveHold(tk, &Plan{}), tk.Prompt)
		}
		tk.mu.Unlock()
	}
	set(main) // nothing of the owner's to go by
	if !c.markCounts(main.ID) {
		t.Error("a mark without the owner's words does not count")
	}
}
