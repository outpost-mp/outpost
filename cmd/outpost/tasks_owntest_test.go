package main

import (
	"strings"
	"testing"
)

// The project's own test command is what runs, whatever the planner wrote. A person who changes it in the plan still
// decides for that plan, and a plan that writes no code runs no tests because of it.
func TestTheProjectsOwnTestCommandWins(t *testing.T) {
	code := []PlanSubtask{{ID: "s1", Files: []string{"a.go"}}}
	look := []PlanSubtask{{ID: "s1", Kind: "investigate"}}
	for name, tc := range map[string]struct {
		plan Plan
		want string
	}{
		"the planner's own idea":         {Plan{TestCommand: "go test .", Subtasks: code}, "sh check.sh"},
		"no tests in the plan":           {Plan{Subtasks: code}, "sh check.sh"},
		"the planner failed":             {Plan{Fallback: true, Subtasks: []PlanSubtask{{ID: "t1", Kind: "investigate", Edits: true}}}, "sh check.sh"},
		"changed by a person":            {Plan{TestCommand: "go test ./x", TestEdited: true, Subtasks: code}, "go test ./x"},
		"emptied by a person":            {Plan{TestEdited: true, Fallback: true, Subtasks: code}, ""},
		"a question about the project":   {Plan{Subtasks: look}, ""},
		"a question, and a deleted file": {Plan{Subtasks: look, Delete: []string{"b.go"}}, "sh check.sh"},
		"mockups":                        {Plan{Mockup: true, Subtasks: code}, ""},
	} {
		c, task := formatController(t, "")
		c.projects["p1"].TestCommand = " sh check.sh "
		if got, _ := c.effectiveTestCommand(task, &tc.plan); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestAPlanNamesTheProjectsOwnTestCommand(t *testing.T) {
	r := newPlanRig(t, strings.Replace(goodPlan, "{", `{"test_edited": true, `, 1))
	r.c.projects["p1"].TestCommand = "sh check.sh"
	r.c.planTask(shortCtx(t), r.task)
	if p := r.task.Plan; p == nil || p.TestCommand != "sh check.sh" || p.TestEdited {
		t.Fatalf("%+v\n%s", p, r.logs())
	}
	if !strings.Contains(r.logs(), "not the planner's (python3 -m unittest)") {
		t.Error(r.logs())
	}

	r = newPlanRig(t, "no plan") // the controller then makes the plan itself
	r.c.projects["p1"].TestCommand = "sh check.sh"
	r.c.planTask(shortCtx(t), r.task)
	if p := r.task.Plan; p == nil || !p.Fallback || p.TestCommand != "sh check.sh" {
		t.Fatalf("%+v\n%s", p, r.logs())
	}
}

func TestAnEditedTestCommandIsNoted(t *testing.T) {
	cur, in := samplePlan(), samplePlan()
	cur.TestCommand, in.TestCommand, in.TestEdited = "sh check.sh", " sh check.sh ", true
	if p, err := cleanEditedPlan(cur, in); err != nil || p.TestEdited {
		t.Fatalf("nothing changed: %+v %v", p, err)
	}
	in.TestCommand = "go test ./x"
	p, err := cleanEditedPlan(cur, in)
	if err != nil || !p.TestEdited {
		t.Fatalf("%+v %v", p, err)
	}
	in = samplePlan()
	in.TestCommand = p.TestCommand
	if p, err = cleanEditedPlan(p, in); err != nil || !p.TestEdited {
		t.Fatalf("a later edit of something else: %+v %v", p, err)
	}
}
