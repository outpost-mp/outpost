package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlwaysNeedsThePersonsOwnOrder(t *testing.T) {
	for text, want := range map[string]bool{
		"merge it": true, "Merge 12": true, "please merge #12": true, "is it green? Merge it.": true,
		"if it is green, merge it": true, "ok, can you merge it": true,
		"is it green?": false, "don't merge it": false, "should I merge it?": false, "what would a merge do": false,
		"wait, merge later": false, "the log says: merged": false, "merge it " + strings.Repeat("x", 400): false,
	} {
		if got := plainRequest(text, askMergeRe); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	for text, want := range map[string]bool{
		"start the checks": true, "run lab again": true, "please rerun the checks": true,
		"did the run pass?": false, "do not run anything": false, "how does a run start?": false,
	} {
		if got := plainRequest(text, askStartRe); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func say(ch *Chat, text string) {
	ch.mu.Lock()
	ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: text})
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
	if _, got := start("", "run smoke again", smoke); !strings.Contains(got, "without asking (Always allow)") || len(s.started) != 2 {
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
	if card, got := start("no", "run smoke", smoke); card == "no card" || got != actionDeclined || len(s.started) != 2 {
		t.Fatalf("changed file must ask: %s / %s", card, got)
	}
}
