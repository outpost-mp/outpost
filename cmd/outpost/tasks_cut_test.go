package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// An answer that stops at the length limit must not leave half a file in the project: the finished file is kept, the
// other one is asked for again with more room.
func TestCutOffAnswerIsNotSaved(t *testing.T) {
	tk := agentTask(t, nil)
	tk.Plan = &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"a.py", "b.py"}}}}
	tk.Subtasks = []*SubtaskState{{ID: "t1"}}
	c := &Controller{nodes: map[string]*NodeRec{"n": {LoadPrefs: &ModelLoad{Ctx: 32768}}}}
	var limits []int
	var asked []string
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		limits = append(limits, spec.Params.MaxTokens)
		asked = append(asked, spec.Messages[1].Content)
		if len(limits) == 1 {
			return &InferenceOutput{Text: "<<<FILE a.py>>>\na = 1\n<<<END>>>\n<<<FILE b.py>>>\ndef half(", FinishReason: "length"}, nil
		}
		return &InferenceOutput{Text: "<<<FILE b.py>>>\nb = 2\n<<<END>>>", FinishReason: "stop"}, nil
	}
	res, err := c.generateSubtask(context.Background(), tk, tk.Plan.Subtasks[0], "n", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"a.py": "a = 1\n", "b.py": "b = 2\n"}; !reflect.DeepEqual(res.files, want) {
		t.Errorf("files %v", res.files)
	}
	if !reflect.DeepEqual(limits, []int{4096, 8192}) || !strings.Contains(asked[1], "cut off before these files were complete: b.py.") {
		t.Errorf("limits %v, second request ends %q", limits, asked[1][max(0, len(asked[1])-300):])
	}
}

// An empty __init__.py is an answer, and files an answer did have are not written again because another is missing.
func TestMissingFileAloneIsAskedAgain(t *testing.T) {
	tk := agentTask(t, nil)
	tk.Plan = &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"p/__init__.py", "a.py", "b.py"}}}}
	tk.Subtasks = []*SubtaskState{{ID: "t1"}}
	c := &Controller{nodes: map[string]*NodeRec{}}
	n := 0
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if n++; n == 1 {
			return &InferenceOutput{Text: "<<<FILE p/__init__.py>>>\n<<<END>>>\n<<<FILE a.py>>>\na = 1\n<<<END>>>\n<<<FILE b.py>>>\n<<<END>>>", FinishReason: "stop"}, nil
		}
		if q := spec.Messages[1].Content; !strings.Contains(q, "complete content for: b.py. ") {
			t.Errorf("second request %q", q)
		} else if !strings.Contains(q, "do not write these again):\n<<<FILE a.py>>>\na = 1\n<<<END>>>") || strings.Count(q, "(complete file)\n<<<END>>>") != 1 {
			t.Errorf("second request does not show a.py or asks for more than b.py: %q", q)
		}
		return &InferenceOutput{Text: "<<<FILE b.py>>>\nb = 2\n<<<END>>>", FinishReason: "stop"}, nil
	}
	res, err := c.generateSubtask(context.Background(), tk, tk.Plan.Subtasks[0], "n", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"p/__init__.py": "", "a.py": "a = 1\n", "b.py": "b = 2\n"}; !reflect.DeepEqual(res.files, want) {
		t.Errorf("files %q", res.files)
	}
}

func TestSideBySideInvestigationsBecomeOne(t *testing.T) {
	p := &Plan{Subtasks: []PlanSubtask{
		{ID: "t1", Title: "A", Kind: "investigate", Instructions: "why a"},
		{ID: "t2", Title: "B", Kind: "Investigate", Instructions: "why b"},
		{ID: "t3", Files: []string{"x.py"}, DependsOn: []string{"t1", "t2"}},
		{ID: "t4", Title: "C", Kind: "investigate", Instructions: "why c", DependsOn: []string{"t3"}},
	}}
	foldInvestigations(p)
	if err := validatePlan(p); err != nil {
		t.Fatal(err)
	}
	if len(p.Subtasks) != 3 || p.Subtasks[0].Instructions != "why a\n\nwhy b" || !reflect.DeepEqual(p.Subtasks[1].DependsOn, []string{"t1"}) || p.Subtasks[2].ID != "t4" {
		t.Errorf("%+v", p.Subtasks)
	}
}

// "Put the package together" must not pull the whole plan into one subtask.
func TestWrapUpSubtaskDoesNotSwallowThePlan(t *testing.T) {
	p := &Plan{Subtasks: []PlanSubtask{
		{ID: "t1", Files: []string{"parser.py"}},
		{ID: "t2", Files: []string{"./roller.py"}, DependsOn: []string{"t1"}},
		{ID: "t3", Files: []string{"parser.py", "roller.py", "test_roller.py"}, DependsOn: []string{"t1", "t2", "t4"}},
		{ID: "t4", Files: []string{"test_roller.py"}, DependsOn: []string{"t2"}},
		{ID: "t5", Files: []string{"README.md"}, DependsOn: []string{"t3"}},
		{ID: "t6", Files: []string{"parser.py", "README.md", "setup.py"}, DependsOn: []string{"t5"}},
	}}
	dropWrapUps(p)
	mergeSharedFiles(p)
	if err := validatePlan(p); err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, s := range p.Subtasks {
		got[s.ID] = s.Files
	}
	want := map[string][]string{"t1": {"parser.py"}, "t2": {"roller.py"}, "t4": {"test_roller.py"}, "t5": {"README.md"}, "t6": {"setup.py"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("subtasks %v", got)
	}
	if deps := p.Subtasks[3].DependsOn; !reflect.DeepEqual(deps, []string{"t1", "t2", "t4"}) {
		t.Errorf("t5 waits for %v", deps)
	}

	// Two halves of one page still become one subtask.
	p = &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"index.html"}}, {ID: "t2", Files: []string{"index.html"}}, {ID: "t3", Files: []string{"index.html"}}}}
	dropWrapUps(p)
	mergeSharedFiles(p)
	if len(p.Subtasks) != 1 {
		t.Errorf("%d subtasks", len(p.Subtasks))
	}
}

func TestRepairDepsMakesThePlanRunnable(t *testing.T) {
	p := &Plan{Subtasks: []PlanSubtask{
		{ID: "t1", Files: []string{"a"}, DependsOn: []string{"t2", "t1", "nope"}},
		{ID: "t2", Files: []string{"b"}, DependsOn: []string{"t3"}},
		{ID: "t3", Files: []string{"c"}, DependsOn: []string{"t1"}},
		{ID: "t4", Files: []string{"d"}, DependsOn: []string{"t5", "t3"}},
		{ID: "t5", Files: []string{"e"}},
	}}
	repairDeps(p)
	if err := validatePlan(p); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{}, {"t3"}, {"t1"}, {"t5", "t3"}, nil} // only what closed the cycle is gone: t4 may wait for a later one
	for i, s := range p.Subtasks {
		if len(s.DependsOn) != len(want[i]) || (len(want[i]) > 0 && !reflect.DeepEqual(s.DependsOn, want[i])) {
			t.Errorf("%s waits for %v, want %v", s.ID, s.DependsOn, want[i])
		}
	}
}
