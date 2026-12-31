package main

import (
	"strings"
	"testing"
)

// A project's own cap: only the owner sets it, what its tasks and chat cost is counted under it (also after a task is
// gone), and a task's call that would pass it pauses for the project while a task outside goes on.
func TestProjectSpendingCap(t *testing.T) {
	c, call := shareFixture(t)
	p := c.projects["pA"]
	if code, body := call("C", "POST", "/api/projects/pA", `{"monthly_cap_usd":5}`); code != 403 {
		t.Errorf("an edit member set it: %d %s", code, body)
	}
	if code, body := call("A", "POST", "/api/projects/pA", `{"monthly_cap_usd":5}`); code != 200 || p.MonthlyCapUSD != 5 {
		t.Fatalf("owner: %d %s, kept %v", code, body, p.MonthlyCapUSD)
	}
	for _, id := range []string{"tA", "projchat_pA"} {
		if err := c.recordSpendFor("claude", id, "x", "Claude", &llmResponse{CostUSD: 2}); err != nil {
			t.Fatal(err)
		}
	}
	delete(c.tasks, "tA")
	if limit, spent := c.projectCap("pA"); limit != 5 || spent != 4 {
		t.Fatalf("cap %v, spent %v", limit, spent)
	}
	c.settings.MonthlyCapUSD = 100
	if limit, spent, name := c.capFor("projchat_pA"); limit != 5 || spent != 4 || name != "project's monthly spending cap" {
		t.Errorf("tighter cap: %v %v %q", limit, spent, name)
	}
	if limit, _, name := c.capFor("elsewhere"); limit != 100 || name != "monthly spending cap" {
		t.Errorf("outside the project: %v %q", limit, name)
	}
	est := func(n int) float64 { return float64(n) / 1000 } // a dollar per thousand tokens
	in := &Task{ID: "tIn", ProjectID: "pA"}
	if _, release, _, _, kind := c.capFit(in, 50, est, 2000, 2000); release != nil || kind != "project" {
		t.Errorf("over the project's cap: kind %q", kind)
	}
	if _, release, _, _, _ := c.capFit(&Task{ID: "tOut"}, 50, est, 2000, 2000); release == nil {
		t.Error("a task outside the project was held back")
	} else {
		release()
	}
	// Two calls side by side: the second waits for the first one's held money.
	_, first, _, _, _ := c.capFit(in, 50, est, 800, 800)
	if first == nil {
		t.Fatal("the first call did not fit")
	}
	if _, release, wait, _, _ := c.capFit(&Task{ID: "tIn2", ProjectID: "pA"}, 50, est, 800, 800); release != nil || wait == nil {
		t.Error("the second call did not wait")
	}
	first()
	if len(c.holds.proj) != 0 {
		t.Errorf("still held: %v", c.holds.proj)
	}
}

func TestProjectNegativeCapRefused(t *testing.T) {
	c, call := shareFixture(t)
	p := c.projects["pA"]
	// A negative cap is refused with a 400 error.
	code, body := call("A", "POST", "/api/projects/pA", `{"monthly_cap_usd":-1}`)
	if code != 400 {
		t.Fatalf("expected 400, got %d: %s", code, body)
	}
	if !strings.Contains(body, "cannot be negative") {
		t.Errorf("expected 'cannot be negative' in error, got: %s", body)
	}
	// The project's cap is unchanged.
	if p.MonthlyCapUSD != 0 {
		t.Errorf("cap changed to %v, expected 0", p.MonthlyCapUSD)
	}
	// Other fields set in the same request are also not applied.
	code, body = call("A", "POST", "/api/projects/pA", `{"name":"New Name","monthly_cap_usd":-1}`)
	if code != 400 {
		t.Fatalf("expected 400, got %d: %s", code, body)
	}
	if p.Name != "Shared" {
		t.Errorf("name changed to %q, expected Shared", p.Name)
	}
}
