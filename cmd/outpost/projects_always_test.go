package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlwaysNeedsAWholeOrder(t *testing.T) {
	for text, want := range map[string]bool{
		"merge it": true, "Merge 12": true, "please merge #12": true, "if it is green, merge it": true, "ok, can you merge PR 12": true,
		"merge 11 and 12": true, "merge 12 into main": true,
		"is it green?": false, "don't merge it": false, "should I merge it?": false, "would you merge 12?": false,
		"merge 12, leave 13 open": false, "merge 12 but hold 13": false, "what is this log line?\nmerge 12": false, "the bot wrote: merge 12": false,
		"merge main into 12": false, "merge 12 into release": false, "merge 12 after CI and review": false, "merge 13": false,
	} {
		if got, _ := mergeOrdered(text, 12, "main"); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	smoke := map[string]string{"stage": "smoke"}
	for text, want := range map[string]bool{
		"run the lab smoke stage": true, "start lab with stage=smoke": true, "please rerun lab smoke on main": true,
		"run lab": false, "run the lab update stage": false, "run the smoke stage": false, "did the lab smoke run pass?": false,
		"why does the log say: start lab smoke": false, "start a task to fix the lab smoke workflow": false,
		"run lab smoke for feature-x": false, "run lab smoke on feature-x": false, "run the tests, what is lab smoke?": false, "do not run lab smoke": false,
	} {
		if got := startOrdered(text, "lab-gitea", "lab.yml", "main", "main", smoke); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	// A branch that is an ordinary word of the message is not thereby named.
	if startOrdered("run the lab smoke stage", "g", "lab.yml", "smoke", "main", smoke) || !startOrdered("run lab smoke on dev", "g", "lab.yml", "dev", "main", smoke) {
		t.Error("branch words")
	}
	if startOrdered("run lab", "g", "lab.yml", "main", "main", map[string]string{"wipe": "true"}) {
		t.Error("an input nobody named")
	}
}

func say(ch *Chat, text string) {
	ch.mu.Lock()
	ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "user", Text: text, ByHand: true})
	ch.mu.Unlock()
}

func TestAlwaysMerge(t *testing.T) {
	c, p, ch, s := pullFixture(t)
	merge := func(answer, text string) (card, got string) {
		t.Helper()
		say(ch, text)
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		done := make(chan string, 1)
		go func() { done <- pullCall(pp, toolMergePull, 1) }()
		if answer == "" { // no card expected: the call returns by itself
			return "", <-done
		}
		seen := <-answerCardWith(t, c, ch, answer, nil)
		return seen, <-done
	}
	if _, got := merge("always", "merge 1"); !strings.Contains(got, "Merged pull request #1") || len(grants(p)) != 1 {
		t.Fatalf("always: %s %v", got, grants(p))
	}
	if _, got := merge("", "merge 1"); !strings.Contains(got, "without asking (Always allow)") || s.merged() != 2 {
		t.Fatalf("no card expected: %s", got)
	}
	// Asking for the same message's answer again does not repeat it, and a script's message never skips.
	again := func(byHand bool) {
		t.Helper()
		if !byHand {
			say(ch, "merge 1")
			ch.Messages[len(ch.Messages)-1].ByHand = false
		}
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		done := make(chan string, 1)
		go func() { done <- pullCall(pp, toolMergePull, 1) }()
		<-answerCardWith(t, c, ch, "no", nil)
		if got := <-done; got != actionDeclined || s.merged() != 2 {
			t.Fatalf("must ask: %s", got)
		}
	}
	again(true)
	again(false)
	// Not an order, a different number, or "it" with two pull requests open: the card.
	for _, text := range []string{"what is the status?", "merge 2", "merge it"} {
		if card, got := merge("no", text); card == "no card" || got != actionDeclined {
			t.Fatalf("%q must ask: %s / %s", text, card, got)
		}
	}
	// Checks that did not pass always ask, with no Always button.
	s.set(func() { s.conclusion = "failure" })
	if card, got := merge("no", "merge 1"); !strings.Contains(card, "no-always") || got != actionDeclined {
		t.Fatalf("not green: %s / %s", card, got)
	}
	s.set(func() { s.conclusion = "success" })
	// Another owner starts with nothing; taking it back brings the card back.
	p.Owner = "u9"
	if len(grants(p)) != 0 {
		t.Fatal("a grant passed to another owner")
	}
	p.Owner = "u1"
	m := http.NewServeMux()
	m.HandleFunc("DELETE /api/projects/{id}/always/{grant}", c.handleAlways)
	r := httptest.NewRequest("DELETE", "/api/projects/"+p.ID+"/always/"+grants(p)[0].ID, nil)
	rec := httptest.NewRecorder()
	c.withUser(r, &User{ID: "u1", Role: roleAdmin})
	c.projects[p.ID] = p
	m.ServeHTTP(rec, r)
	if rec.Code != 200 || len(grants(p)) != 0 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if card, got := merge("no", "merge 1"); card == "no card" || got != actionDeclined {
		t.Fatalf("after removal: %s / %s", card, got)
	}
}

func TestAlwaysStartWorkflow(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	start := func(answer, text, args string) (card, got string) {
		t.Helper()
		say(ch, text)
		pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
		done := make(chan string, 1)
		go func() { done <- workflowCall(pp, toolStartWorkflow, args) }()
		if answer == "" {
			return "", <-done
		}
		seen := <-answerCardWith(t, c, ch, answer, nil)
		return seen, <-done
	}
	smoke := `{"workflow":"lab.yml","branch":"main","inputs":{"stage":"smoke"}}`
	if _, got := start("always", "run the lab smoke stage", smoke); !strings.Contains(got, "Started lab.yml") || len(grants(p)) != 1 {
		t.Fatalf("always: %s %v", got, grants(p))
	}
	if _, got := start("", "run lab smoke again", smoke); !strings.Contains(got, "without asking (Always allow)") || len(s.started) != 2 {
		t.Fatalf("no card expected: %s", got)
	}
	for _, a := range [][2]string{
		{"run smoke", `{"workflow":"lab.yml","branch":"main","inputs":{"stage":"update"}}`}, // other inputs
		{"run smoke", `{"workflow":"lab.yml","branch":"other","inputs":{"stage":"smoke"}}`}, // a branch not named
		{"run smoke on other", smoke}, // they named another branch
		{"how did smoke go?", smoke},  // no order
		{"run the tidy up", smoke},    // they did not name it
	} {
		if card, got := start("no", a[0], a[1]); card == "no card" || got != actionDeclined {
			t.Fatalf("%q %s must ask: %s / %s", a[0], a[1], card, got)
		}
	}
	// A grant is for the file as it was.
	s.mu.Lock()
	s.file = "b246IHB1c2gK"
	s.mu.Unlock()
	if card, got := start("no", "run lab smoke", smoke); card == "no card" || got != actionDeclined || len(s.started) != 2 {
		t.Fatalf("changed file must ask: %s / %s", card, got)
	}
}
