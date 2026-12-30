package main

import "testing"

// A follow-up whose planner names no test command is tested like the request before it.
func TestFollowUpKeepsTheTestCommand(t *testing.T) {
	write := []PlanSubtask{{ID: "t1", Files: []string{"a.js"}}}
	look := []PlanSubtask{{ID: "t1", Kind: "investigate"}}
	msg := func(round int, p Plan) TaskMessage { return TaskMessage{Kind: "plan", Round: round, Plan: &p} }
	first := msg(1, Plan{Subtasks: write, TestCommand: "node --test", SetupCommand: "npm ci"})
	for name, x := range map[string]struct {
		before      []TaskMessage
		plan        Plan
		test, setup string
	}{
		"left out":              {[]TaskMessage{first}, Plan{Subtasks: write}, "node --test", "npm ci"},
		"its own setup":         {[]TaskMessage{first}, Plan{Subtasks: write, SetupCommand: "npm install"}, "node --test", "npm install"},
		"its own command":       {[]TaskMessage{first}, Plan{Subtasks: write, TestCommand: "npm test"}, "npm test", ""},
		"changes nothing":       {[]TaskMessage{first}, Plan{Subtasks: look}, "", ""},
		"left out twice":        {[]TaskMessage{first, msg(2, Plan{Subtasks: write})}, Plan{Subtasks: write}, "node --test", "npm ci"},
		"after a look":          {[]TaskMessage{first, msg(2, Plan{Subtasks: look})}, Plan{Subtasks: write}, "node --test", "npm ci"},
		"a person removed it":   {[]TaskMessage{first, msg(2, Plan{Subtasks: write, TestEdited: true})}, Plan{Subtasks: write}, "", ""},
		"never had one":         {[]TaskMessage{msg(1, Plan{Subtasks: write})}, Plan{Subtasks: write}, "", ""},
		"replaced plan ignored": {[]TaskMessage{{Kind: "plan", Round: 1, Superseded: true, Plan: first.Plan}}, Plan{Subtasks: write}, "", ""},
		"this round's ignored":  {[]TaskMessage{msg(3, *first.Plan)}, Plan{Subtasks: write}, "", ""},
	} {
		tk := &Task{ID: "t1", dir: t.TempDir(), Round: 3, Messages: x.before}
		p := x.plan
		tk.keepTestCommand(&p)
		tk.flush()
		if p.TestCommand != x.test || p.SetupCommand != x.setup {
			t.Errorf("%s: test %q, setup %q", name, p.TestCommand, p.SetupCommand)
		}
	}
}
