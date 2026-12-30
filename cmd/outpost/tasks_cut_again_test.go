package main

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// An answer that is cut off a second time is followed by something else than the same request again: more room for edits
// that were being written, else the planner (or, with a paid planner, a last try that does not run the same way).
func TestACutOffAnswerIsNotTriedTheSameWayAgain(t *testing.T) {
	const talk, edits = "Let me think about this. ", "<<<EDIT docs/using-tasks.md>>>\n<<<OLD>>>\nSome line"
	for name, tc := range map[string]struct {
		text    string
		ctx     int
		planner string
		limits  []int
	}{
		"only talking":                {talk, 65536, "node:n1", []int{4096, 4096}},
		"writing edits, room to give": {edits, 65536, "node:n1", []int{4096, 4096, 8192}},
		"writing edits, no room":      {edits, 8192, "node:n1", []int{4096, 4096}},
		"paid planner is not earlier": {talk, 65536, "claude", []int{4096, 4096, 4096}},
	} {
		r := bigDocRig(t)
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: tc.ctx}
		r.task.Planner = tc.planner
		var limits []int
		var temps []float64
		r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
			limits = append(limits, spec.Params.MaxTokens)
			temps = append(temps, *spec.Params.Temperature)
			if p := spec.Messages[len(spec.Messages)-1].Content; len(limits) > 1 && !strings.Contains(p, "cut off for being too long") {
				t.Errorf("%s: the model is not told why it is asked again: %s", name, p[len(p)-600:])
			}
			return &InferenceOutput{Text: tc.text, FinishReason: "length"}, nil
		}
		_, err := r.c.generateSubtask(shortCtx(t), r.task, r.spec, "n1", "", true)
		if err == nil || !slices.Equal(limits, tc.limits) {
			t.Errorf("%s: limits %v, want %v (%v)", name, limits, tc.limits, err)
		}
		if tc.planner == "claude" && temps[len(temps)-1] <= temps[0] {
			t.Errorf("%s: temperatures %v", name, temps)
		}
	}
}

// New files get more room each time, and end at the second cut once there is no more to give.
func TestACutOffNewFileStopsWhenThereIsNoMoreRoom(t *testing.T) {
	for ctxSize, want := range map[int][]int{8192: {4096, 4096}, 65536: {4096, 8192, 16384}} {
		tk := agentTask(t, nil)
		tk.Planner = "node:n" // local: a paid one is asked no sooner than after three tries
		tk.Plan = &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"a.py"}}}}
		tk.Subtasks = []*SubtaskState{{ID: "t1"}}
		c := &Controller{nodes: map[string]*NodeRec{"n": {LoadPrefs: &ModelLoad{Ctx: ctxSize}}}}
		var limits []int
		c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
			limits = append(limits, spec.Params.MaxTokens)
			return &InferenceOutput{Text: "<<<FILE a.py>>>\ndef half(", FinishReason: "length"}, nil
		}
		if _, err := c.generateSubtask(context.Background(), tk, tk.Plan.Subtasks[0], "n", "", true); err == nil || !slices.Equal(limits, want) {
			t.Errorf("%d tokens of context: limits %v, want %v (%v)", ctxSize, limits, want, err)
		}
	}
}
