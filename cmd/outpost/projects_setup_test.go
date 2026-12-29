package main

import "testing"

// The project's setup command replaces the planner's, goes in front of an agent's commands, gives way to one the
// person edited in the plan, and only the owner sets it.
func TestProjectSetupCommand(t *testing.T) {
	c, call := shareFixture(t)
	p := c.projects["pA"]
	if code, body := call("C", "POST", "/api/projects/pA", `{"setup_command":"go mod download"}`); code != 403 {
		t.Errorf("an edit member set it: %d %s", code, body)
	}
	if code, body := call("A", "POST", "/api/projects/pA", `{"setup_command":" go mod download "}`); code != 200 || p.SetupCommand != "go mod download" {
		t.Fatalf("owner: %d %s, kept %q", code, body, p.SetupCommand)
	}
	task := &Task{ID: "tS", ProjectID: "pA"}
	if got := c.agentSetupCommand(task); got != "go mod download" {
		t.Errorf("before a plan: %q", got)
	}
	plan := &Plan{SetupCommand: "make deps"}
	c.useOwnSetupCommand(task, plan)
	task.Plan = plan
	if plan.SetupCommand != "go mod download" || c.setupCommand(task, plan) != "go mod download" {
		t.Errorf("plan has %q", plan.SetupCommand)
	}
	edited, err := cleanEditedPlan(plan, &Plan{Title: "t", SetupCommand: "make other", Subtasks: []PlanSubtask{{ID: "t1", Title: "a", Instructions: "b", Files: []string{"a.txt"}}}})
	if err != nil || !edited.SetupEdited {
		t.Fatalf("edited: %v", err)
	}
	task.Plan = edited
	if c.setupCommand(task, edited) != "make other" || c.agentSetupCommand(task) != "make other" {
		t.Errorf("the person's command does not win: %q %q", c.setupCommand(task, edited), c.agentSetupCommand(task))
	}
	p.SetupCommand = ""
	task.Plan = &Plan{SetupCommand: "make deps"}
	if c.agentSetupCommand(task) != "" || c.setupCommand(task, task.Plan) != "make deps" {
		t.Error("without a project command nothing changes")
	}
}
