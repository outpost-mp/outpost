package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// bigDoc is a document like the one a task destroyed: 821 lines, about 113 KB, each line different.
func bigDoc() string {
	var b strings.Builder
	for i := range 821 {
		if i%40 == 0 {
			fmt.Fprintf(&b, "## Section %d\n", i/40)
			continue
		}
		fmt.Fprintf(&b, "Paragraph %d tells how the cluster handles case %d, with %s.\n", i, i*7, strings.Repeat(fmt.Sprintf("detail%d ", i), 11))
	}
	return strings.Replace(b.String(), "Paragraph 500 tells", "A finished task can be downloaded as a zip. Paragraph 500 tells", 1)
}

const bigDocAsk = `In docs/using-tasks.md change the sentence "A finished task can be downloaded as a zip." to "A finished task can be downloaded as a .zip file."`

// bigDocRig is a task that is to change one sentence in that document, on a node with a context of 16,384 tokens.
func bigDocRig(t *testing.T) *bonRig {
	r := newBonRig(t, map[string]string{"n1": "coder-30b"})
	r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: 16384}
	r.spec = PlanSubtask{ID: "s1", Title: "Change the sentence", Files: []string{"docs/using-tasks.md"}, Instructions: bigDocAsk}
	r.task.Plan.Subtasks[0] = r.spec
	r.task.Round = 1
	r.task.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: bigDocAsk, Round: 1})
	writeAt(t, filepath.Join(r.task.repoDir(), "docs/using-tasks.md"), bigDoc())
	return r
}

func (r *bonRig) doc() string { return textAt(filepath.Join(r.task.repoDir(), "docs/using-tasks.md")) }

// A worker that was shown part of a file does not replace all of it, whatever it answers.
func TestAFileShownInPartIsNotReplacedWhole(t *testing.T) {
	r := bigDocRig(t)
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		return &InferenceOutput{Text: "<<<FILE docs/using-tasks.md>>>\n# Using tasks\n" + strings.Repeat("Something made up.\n", 70) + "<<<END>>>", FinishReason: "stop"}, nil
	}
	err := r.c.runSubtask(shortCtx(t), r.task, r.spec, "n1")
	if r.doc() != bigDoc() {
		t.Fatalf("the file has %d lines now (%v)", strings.Count(r.doc(), "\n"), err)
	}
	if err == nil {
		t.Error("the subtask counts as done")
	}
}
