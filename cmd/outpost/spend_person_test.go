package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// What a member spent in a shared project's chat had no owner, so it was missing from their Usage page.
func TestAMembersProjectChatCostIsTheirs(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}}
	p := &Project{ID: "proj_a", Owner: "owner"}
	if got := spendIDFor("projchat_", p, "owner"); got != "projchat_proj_a" {
		t.Fatalf("owner: %s", got)
	}
	for _, uid := range []string{"owner", "member"} {
		if err := c.recordSpendFor("claude", spendIDFor("projchat_", p, uid), "Shed · project chat", "Claude", &llmResponse{CostUSD: 1}, uid); err != nil {
			t.Fatal(err)
		}
	}
	c.projects = map[string]*Project{p.ID: p}
	if got := c.spendProject(spendIDFor("projchat_", p, "member")); got != p.ID {
		t.Errorf("a member's cost is not the project's: %q", got)
	}
	for _, uid := range []string{"owner", "member"} {
		if v := c.spendViewFor("", time.Now(), uid); v.Total != 1 {
			t.Errorf("%s sees %v", uid, v.Total)
		}
	}
	c.spendDeleted("projchat_proj_a")
	b, err := os.ReadFile(c.spendLedger().path)
	if err != nil || strings.Contains(string(b), "Shed") {
		t.Errorf("a deleted project's name stays: %v %s", err, b)
	}
	c.forgetJobs("proj_a")
	if err := c.recordSpendFor("claude", "projchat_proj_a@late", "Shed · project chat", "Claude", &llmResponse{CostUSD: 1}, "late"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(c.spendLedger().path); strings.Contains(string(b), "Shed") {
		t.Errorf("a late cost brings the name back: %s", b)
	}
}
