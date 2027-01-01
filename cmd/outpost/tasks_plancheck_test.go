package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestNumberedRequest(t *testing.T) {
	text, got := numberedRequest("Write a cache. It is small; it is safe.\n\n- `Get(k). x`: an entry older than ttl (e.g. 5 s. or so) is gone. Version 1.5 is fine.\n```\ngo run . export\n```")
	want := []string{"Write a cache.", "It is small;", "it is safe.", "- `Get(k). x`: an entry older than ttl (e.g. 5 s. or so) is gone.", "Version 1.5 is fine."}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	for _, s := range []string{"[1] Write a cache. [2] It is small; [3] it is safe.\n", "[4] - `Get(k). x`", "```\ngo run . export\n```"} {
		if !strings.Contains(text, s) {
			t.Errorf("%q is not in\n%s", s, text)
		}
	}
}

const diceRequest = "Write a dice game. A roll of 6 counts double. Only the last three rolls are kept."

// aboutSentence is the answer about one sentence of diceRequest.
func aboutSentence(odd, want, got string, same bool) string {
	b, _ := json.Marshal(map[string]any{"rule": "r", "places": "p", "odd": odd, "request": want, "instructions": got, "same": same})
	return string(b)
}

var (
	rightDice = aboutSentence("none", "none", "none", true)
	wrongDice = aboutSentence("A 6 is rolled.", "12 points.", "6 points.", false)
)

func TestComparePlan(t *testing.T) {
	p := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"a.py"}, Instructions: "a six counts once"}}}
	p.TestCommand = "python3 -m unittest"
	p.Subtasks = append(p.Subtasks, PlanSubtask{ID: "t2", Files: []string{"README.md"}, Instructions: "describe it"})
	if text := planCheckText(p); !strings.Contains(text, "instructions of their own: README.md") || strings.Contains(text, "describe it") || !strings.Contains(text, "runs the tests with: python3") {
		t.Error(text)
	}
	always := func() bool { return true }
	run := func(more func() bool, answers ...string) (found, kept []PlanDiff, asks []llmRequest, err error) {
		found, kept, err = comparePlan(diceRequest, p, more, func(r llmRequest) (string, error) {
			asks = append(asks, r)
			if a := answers[len(asks)-1]; a != "error" {
				return a, nil
			}
			return "", errors.New("no answer")
		})
		return
	}
	found, kept, asks, err := run(always, rightDice, wrongDice, wrongDice, `{"decisions":[{"case":1,"says":"","decision":"B"},{"case":2,"says":"","decision":"B"},{"case":1,"decision":"B"},{"case":7,"decision":"A"}]}`)
	if err != nil || len(asks) != 4 || len(found) != 2 || len(kept) != 1 || kept[0] != (PlanDiff{Request: "A roll of 6 counts double.", Case: "A 6 is rolled.", Want: "12 points.", Got: "6 points."}) {
		t.Errorf("%d calls, found %+v, kept %+v, %v", len(asks), found, kept, err)
	}
	// Each sentence has its own question, after the same long beginning.
	same := asks[0].User[:strings.Index(asks[0].User, "Look only at")]
	if !strings.HasPrefix(asks[1].User, same) || !strings.HasSuffix(asks[1].User, "sentence [2]: A roll of 6 counts double.") || !strings.Contains(same, "a six counts once") {
		t.Errorf("asked %s", asks[1].User)
	}
	// The last call can't tell which result is the plan's, and who always says A confirms only half.
	last := asks[3].System + asks[3].User
	if !strings.Contains(last, "A says: 6 points.\nB says: 12 points.") || !strings.Contains(last, "A says: 12 points.\nB says: 6 points.") || strings.Contains(last, "instructions") || strings.Contains(last, "counts once") {
		t.Error(last)
	}
	// No difference: the last call is not made. The same result twice, or an empty one, is no difference.
	if found, _, asks, err := run(always, rightDice, aboutSentence("a", "Gone.", "gone.", false), aboutSentence("a", "gone", "", false)); len(asks) != 3 || found != nil || err != nil {
		t.Errorf("%d calls, %+v, %v", len(asks), found, err)
	}
	// Out of time after two sentences: what was found is still decided.
	n := 0
	if _, kept, asks, _ := run(func() bool { n++; return n < 3 }, rightDice, wrongDice, `{"decisions":[{"case":1,"decision":"B"}]}`); len(asks) != 3 || len(kept) != 1 {
		t.Errorf("%d calls, %+v", len(asks), kept)
	}
	if _, kept, asks, err := run(always, "hm", "{}", "hm"); len(asks) != 3 || kept != nil || err == nil {
		t.Errorf("%d calls, %+v, %v", len(asks), kept, err)
	}
	if _, kept, asks, err := run(always, wrongDice, "error"); len(asks) != 2 || kept != nil || err == nil {
		t.Errorf("%d calls, %+v, %v", len(asks), kept, err)
	}
}

func TestComparePlanLeavesOutWhatIsTooLong(t *testing.T) {
	ask := func(llmRequest) (string, error) { return "", errors.New("asked") }
	always := func() bool { return true }
	p := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"a.py"}, Instructions: "write it"}}}
	docs := &Plan{TestCommand: "go test", Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"README.md"}, Instructions: "write it"}}}
	if _, _, err := comparePlan("Write it.", p, always, ask); err == nil {
		t.Error("a plain request was not checked")
	}
	for _, k := range []struct {
		req string
		p   *Plan
	}{{"", p}, {strings.Repeat("Do this one thing. ", 41), p}, {strings.Repeat("x", maxCheckRequest+1), p}, {"Write it.", docs},
		{"Write it.", &Plan{Subtasks: []PlanSubtask{{ID: "t1", Instructions: strings.Repeat("x", maxCheckPlan)}}}}} {
		if _, _, err := comparePlan(k.req, k.p, always, ask); err != nil {
			t.Errorf("%.30q was checked", k.req)
		}
	}
}

func planCheckRig(t *testing.T, answers ...string) *planRig {
	r := newPlanRig(t, answers...)
	r.c.settings.PlanCheck = true
	r.task.Prompt, r.task.Messages[0].Text = diceRequest, diceRequest
	return r
}

func TestAPlanAgainstTheRequestIsNoted(t *testing.T) {
	r := planCheckRig(t, goodPlan, rightDice, wrongDice, rightDice, `{"decisions":[{"case":1,"says":"double","decision":"B"}]}`)
	r.c.planTask(shortCtx(t), r.task)
	if r.kinds() != "awaiting_approval: text plan" || len(r.asks) != 5 || len(r.task.Plan.Differs) != 1 {
		t.Fatalf("%s, %d calls, %+v\n%s", r.kinds(), len(r.asks), r.task.Plan, r.logs())
	}
	if !strings.Contains(r.asks[1], "[2] A roll of 6 counts double.") || !strings.Contains(r.asks[1], "write roll()") || !strings.Contains(r.asks[4], "A says: 6 points.") || r.specs[1].Params.JSONSchema == nil {
		t.Errorf("asked %s", r.asks[1])
	}
	if !strings.Contains(r.logs(), "goes against the request") {
		t.Error(r.logs())
	}
	worker := r.c.subtaskPromptWith(r.task, r.task.Plan.Subtasks[0], 20000, true)
	for where, text := range map[string]string{"worker": worker, "fixer": fixRequest(r.task, 20000)} {
		if !strings.Contains(text, "The user says: A roll of 6 counts double.") {
			t.Errorf("the %s is not told:\n%s", where, text)
		}
	}
	if r.task.Plan.Subtasks[0].Instructions != "write roll()" {
		t.Error("the plan itself was changed")
	}

	// A new title leaves the notes. Once a person has changed the instructions by hand, theirs are what counts.
	edited := *r.task.Plan
	edited.Differs, edited.Title, edited.Subtasks = nil, "Dice", slices.Clone(edited.Subtasks)
	if p, err := cleanEditedPlan(r.task.Plan, &edited); err != nil || len(p.Differs) != 1 {
		t.Errorf("%+v %v", p, err)
	}
	edited.Subtasks[0].Instructions = "write a roll where a 6 is doubled"
	if p, err := cleanEditedPlan(r.task.Plan, &edited); err != nil || len(p.Differs) != 0 {
		t.Errorf("%+v %v", p, err)
	}
}

// Whatever goes wrong with the check, the plan comes as it would without it.
func TestThePlanCheckNeverStopsAPlan(t *testing.T) {
	for name, answers := range map[string][]string{
		"not confirmed":    {rightDice, wrongDice, rightDice, `{"decisions":[{"case":1,"says":"","decision":"open"}]}`},
		"nothing found":    {rightDice, rightDice, rightDice},
		"no usable answer": {"hm", "hm", "hm"},
		"first call fails": {"error"},
		"last call fails":  {rightDice, wrongDice, rightDice, "error"},
	} {
		r := planCheckRig(t, append([]string{goodPlan}, answers...)...)
		r.c.planTask(shortCtx(t), r.task)
		if r.kinds() != "awaiting_approval: text plan" || len(r.task.Plan.Differs) != 0 {
			t.Errorf("%s: %s %+v\n%s", name, r.kinds(), r.task.Plan, r.logs())
		}
		if s := r.c.subtaskPromptWith(r.task, r.task.Plan.Subtasks[0], 20000, true); strings.Contains(s, "The user says") {
			t.Errorf("%s: %s", name, s)
		}
	}
}

func TestThePlanCheckIsOffUnlessSwitchedOn(t *testing.T) {
	r := planCheckRig(t, goodPlan)
	r.c.settings.PlanCheck = false
	r.c.planTask(shortCtx(t), r.task)
	if len(r.asks) != 1 {
		t.Errorf("%d calls", len(r.asks))
	}
	r = planCheckRig(t, goodPlan)
	r.task.Planner = "claude"
	r.c.checkPlan(shortCtx(t), r.task, &Plan{Subtasks: []PlanSubtask{{ID: "s1", Files: []string{"a.py"}, Instructions: "x"}}})
	if len(r.asks) != 0 {
		t.Error("a paid planner was asked")
	}
}
