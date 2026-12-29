package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

const bigDocEdit = "<<<EDIT docs/using-tasks.md>>>\n<<<OLD>>>\nA finished task can be downloaded as a zip.\n<<<NEW>>>\nA finished task can be downloaded as a .zip file.\n<<<END>>>\n"

func bigDocDone() string {
	return strings.Replace(bigDoc(), "downloaded as a zip.", "downloaded as a .zip file.", 1)
}

// The small node makes the one-sentence change all the same: it is shown the sentence and names what replaces it. Each
// answer that cannot be used is sent back with the reason.
func TestASmallNodeChangesOneSentenceOfABigFile(t *testing.T) {
	r := bigDocRig(t)
	var asked []string
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		p := spec.Messages[len(spec.Messages)-1].Content
		asked = append(asked, p)
		if len(p) > 16384*3 {
			t.Errorf("a prompt of %d bytes does not fit the node", len(p))
		}
		if len(asked) == 1 {
			return &InferenceOutput{Text: strings.Replace(bigDocEdit, "task can be", "job can be", 1), FinishReason: "stop"}, nil
		}
		return &InferenceOutput{Text: bigDocEdit, FinishReason: "stop"}, nil
	}
	if err := r.c.runSubtask(shortCtx(t), r.task, r.spec, "n1"); err != nil {
		t.Fatal(err)
	}
	if r.doc() != bigDocDone() {
		t.Fatalf("the file has %d lines now, or the wrong change", strings.Count(r.doc(), "\n"))
	}
	if len(asked) != 2 || !strings.Contains(asked[0], "<<<PART docs/using-tasks.md") || !strings.Contains(asked[0], "A finished task can be downloaded as a zip.") || strings.Contains(asked[0], "<<<FILE docs/using-tasks.md>>>") {
		t.Errorf("%d requests; the first has not what it needs: %s", len(asked), clipText(asked[0], 3000))
	}
	if !strings.Contains(asked[1], "is not in docs/using-tasks.md") {
		t.Error("the worker was not told what was wrong")
	}
	if strings.Contains(r.logs(), "may be incomplete") {
		t.Errorf("log: %s", r.logs())
	}
}

// The reviewer of a change in a big file sees what was removed, and what it answers is held to the same rule.
func TestTheReviewerSeesWhatWasRemoved(t *testing.T) {
	for name, c := range map[string]struct{ left, answer, want string }{
		"puts it back":     {strings.Replace(bigDocDone(), "## Section 3\n", "", 1), "<<<EDIT docs/using-tasks.md>>>\n<<<OLD>>>\nParagraph 121 tells\n<<<NEW>>>\n## Section 3\nParagraph 121 tells\n<<<END>>>", bigDocDone()},
		"writes a new one": {bigDocDone(), "<<<FILE docs/using-tasks.md>>>\n" + strings.Repeat("Made up.\n", 900) + "<<<END>>>", bigDocDone()},
	} {
		t.Run(name, func(t *testing.T) {
			r := bigDocRig(t)
			r.c.liveLocked("n2").conn, r.c.liveLocked("n2").hb = &nodeConn{}, &Heartbeat{InferenceRdy: true, LoadedModel: "coder-30b"}
			r.c.nodes["n2"] = &NodeRec{ID: "n2", Name: "n2", LoadPrefs: &ModelLoad{Ctx: 16384}}
			if err := r.task.writeFile("docs/using-tasks.md", c.left); err != nil {
				t.Fatal(err)
			}
			prompt := ""
			r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
				prompt = spec.Messages[len(spec.Messages)-1].Content
				return &InferenceOutput{Text: c.answer, FinishReason: "stop"}, nil
			}
			r.c.reviewSubtask(shortCtx(t), r.task, r.spec, "n1")
			if !strings.Contains(prompt, "\n-") || !strings.Contains(prompt, "What changed in docs/using-tasks.md") || len(prompt) > 16384*3 {
				t.Errorf("the reviewer was shown %d bytes: %s", len(prompt), clipText(prompt, 2000))
			}
			if name == "puts it back" && !strings.Contains(prompt, "-## Section 3") {
				t.Error("the reviewer did not see the line that is gone")
			}
			if r.doc() != c.want {
				t.Errorf("the file has %d lines now: %s", strings.Count(r.doc(), "\n"), r.logs())
			}
		})
	}
}

func TestReviewerIsWarnedOfALostFile(t *testing.T) {
	r := bigDocRig(t)
	if err := r.task.writeFile("docs/using-tasks.md", "# Using tasks\n"); err != nil {
		t.Fatal(err)
	}
	text, _ := reviewFiles(r.task, r.spec, 20000)
	if !strings.Contains(text, "WARNING: 821 of the 821 lines") || len(text) > 22000 {
		t.Errorf("%d bytes: %s", len(text), clipText(text, 1500))
	}
}

// When Claude writes a subtask itself, the same holds.
func TestThePlannerDoesNotReplaceABigFileItSawInPart(t *testing.T) {
	r := newFixRig(t, nil, []string{"<<<FILE big.md>>>\nmade up\n<<<END>>>", "<<<EDIT big.md>>>\n<<<OLD>>>\nThe answer is 41.\n<<<NEW>>>\nThe answer is 42.\n<<<END>>>"})
	big := strings.Repeat("A long line of the real document.\n", r.c.plannerBudget(r.task)/30+10) + "The answer is 41.\n"
	writeAt(t, filepath.Join(r.task.repoDir(), "big.md"), big)
	spec := PlanSubtask{ID: "s9", Title: "Fix the number", Files: []string{"big.md"}, Instructions: `Change "The answer is 41." to say 42.`}
	r.task.Plan.Subtasks = append(r.task.Plan.Subtasks, spec)
	r.task.Subtasks = append(r.task.Subtasks, &SubtaskState{ID: "s9", Status: "running"})
	if err := r.c.plannerWritesSubtask(shortCtx(t), r.task, spec); err != nil {
		t.Fatal(err)
	}
	if got := textAt(filepath.Join(r.task.repoDir(), "big.md")); got != strings.Replace(big, "41", "42", 1) {
		t.Errorf("big.md has %d bytes, had %d", len(got), len(big))
	}
}

// A fix may edit a file it was not shown whole, and may not cut down one that it was.
func TestAFixEditsInPlace(t *testing.T) {
	r := newFixRig(t, nil, nil)
	code := bigFile(60) + "x = 1\n"
	writeAt(t, filepath.Join(r.task.repoDir(), "a.py"), code)
	write := func(answer, prompt string, plan *Plan) []string {
		return r.task.writeAnswer(&llmResponse{Text: answer}, prompt, "a fix", plan, nil)
	}
	edit := "<<<EDIT a.py>>>\n<<<OLD>>>\nx = 1\n<<<NEW>>>\nx = 2\n<<<END>>>"
	if got := write(edit, "", r.task.Plan); len(got) != 1 || textAt(filepath.Join(r.task.repoDir(), "a.py")) != bigFile(60)+"x = 2\n" {
		t.Errorf("the edit was not made: %v", got)
	}
	code = bigFile(60) + "x = 2\n"
	shown := "<<<FILE a.py>>>\n" + code + "<<<END>>>\n"
	stub := "<<<FILE a.py>>>\nx = 3\n<<<END>>>"
	if got := write(stub, shown, r.task.Plan); len(got) != 0 || textAt(filepath.Join(r.task.repoDir(), "a.py")) != code {
		t.Errorf("a fix cut the file down: %v", got)
	}
	if got := write(stub, shown, &Plan{Rewrite: []string{"a.py"}}); len(got) != 1 {
		t.Errorf("a rewrite that was asked for is refused: %v", got)
	}
}

// The parts of a big file that a prompt shows are the ones the request is about.
func TestFilePartsShowThePlace(t *testing.T) {
	doc := bigDoc()
	for hint, want := range map[string]string{
		bigDocAsk: "A finished task can be downloaded as a zip.",
		"Under the heading \"Section 13\" add a line about pools.": "## Section 13\n",
		"FAIL\nusing-tasks.md:701: something is off":               "Paragraph 700 tells",
		"say more about detail333 there":                           "Paragraph 333 tells",
	} {
		got := fileParts("docs/using-tasks.md", doc, hint, 6000)
		if !strings.Contains(got, want) || len(got) > 6100 {
			t.Errorf("%q: %d bytes without the place: %s", hint, len(got), clipText(got, 800))
		}
	}
	if got := fileParts("a.min.js", strings.Repeat("var a=1;", 20000), "change a", 3000); len(got) > 3100 || !strings.Contains(got, "var a=1;") {
		t.Errorf("one long line: %d bytes", len(got))
	}
}

// A planner and a fixer whose context cannot hold a big file still see the place it is about, so that the plan can quote it
// and the fix can edit it.
func TestTheProjectsFilesShowThePlaceInABigOne(t *testing.T) {
	repo := t.TempDir()
	writeAt(t, filepath.Join(repo, "docs/using-tasks.md"), bigDoc())
	writeAt(t, filepath.Join(repo, "main.go"), "package main\n")
	const place = "A finished task can be downloaded as a zip."
	for name, got := range map[string]string{
		"planner":            plannerFiles(repo, 24000, []string{"main.go"}, bigDocAsk),
		"asked for the file": wantedFiles(repo, []string{"docs/using-tasks.md", "main.go"}, 8000, bigDocAsk),
		"fixer":              repoSnapshotFirst(repo, 12000, "docs/using-tasks.md:501: "+place),
	} {
		if !strings.Contains(got, place) || !strings.Contains(got, "package main") || len(got) > 24000 {
			t.Errorf("%s: %d bytes: %s", name, len(got), clipText(got, 1200))
		}
	}
}

// A worker that writes the whole file out all the same, as an instruction in the plan may ask it to, and is cut off, gets no
// more room for that: it is asked for the lines that change.
func TestACutOffAnswerIsNotRepeatedLonger(t *testing.T) {
	for name, size := range map[string]int{"too long to write out": 400, "short enough, but it did not fit": 100} {
		r := bigDocRig(t)
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: 65536}
		doc := strings.Repeat("Some line of the handbook, like all of the others.\n", size) + "A finished task can be downloaded as a zip.\n"
		writeAt(t, filepath.Join(r.task.repoDir(), "docs/using-tasks.md"), doc)
		r.spec.Instructions = "Output the complete docs/using-tasks.md with exactly one sentence changed. " + bigDocAsk
		var room []int
		r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
			room = append(room, spec.Params.MaxTokens)
			if len(room) == 1 {
				return &InferenceOutput{Text: "<<<FILE docs/using-tasks.md>>>\n" + doc[:3000], FinishReason: "length"}, nil
			}
			if p := spec.Messages[len(spec.Messages)-1].Content; !strings.Contains(p, "<<<EDIT docs/using-tasks.md>>>") || strings.Contains(p, "each one complete, and keep them compact") {
				t.Errorf("%s: the second request does not ask for edits: %s", name, clipText(p[len(p)-1500:], 1500))
			}
			return &InferenceOutput{Text: bigDocEdit, FinishReason: "stop"}, nil
		}
		if err := r.c.runSubtask(shortCtx(t), r.task, r.spec, "n1"); err != nil {
			t.Fatal(name, err)
		}
		if r.doc() != strings.Replace(doc, "as a zip.", "as a .zip file.", 1) || len(room) != 2 || room[1] > room[0] {
			t.Errorf("%s: %d bytes, limits %v", name, len(r.doc()), room)
		}
	}
}

// A big file that is to be written anew is not held to edits.
func TestABigFileCanBeWrittenAnew(t *testing.T) {
	r := bigDocRig(t)
	r.task.Plan.Rewrite = []string{"docs/using-tasks.md"}
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if p := spec.Messages[len(spec.Messages)-1].Content; strings.Contains(p, "<<<EDIT docs/using-tasks.md>>>\n<<<OLD>>>\n(lines") || !strings.Contains(p, "is to be written anew") {
			t.Errorf("asked for edits: %s", clipText(p, 2000))
		}
		return &InferenceOutput{Text: "<<<FILE docs/using-tasks.md>>>\n# New\n<<<END>>>", FinishReason: "stop"}, nil
	}
	if err := r.c.runSubtask(shortCtx(t), r.task, r.spec, "n1"); err != nil || r.doc() != "# New\n" {
		t.Errorf("%v: %d bytes", err, len(r.doc()))
	}
}

// Claude, writing the file itself after the nodes failed, is not paid for writing all of it out again.
func TestClaudeIsNotPaidForAWholeBigFile(t *testing.T) {
	var limits []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MaxTokens int `json:"max_tokens"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		limits = append(limits, req.MaxTokens)
		text, stop := "<<<FILE docs/using-tasks.md>>>\n# Section 0\n", "max_tokens"
		if len(limits) > 1 {
			text, stop = bigDocEdit, "end_turn"
		}
		json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "stop_reason": stop, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	c := &Controller{dataDir: t.TempDir()}
	enc, _ := c.encrypt("sk-test")
	c.settings = defaultSettings()
	c.settings.AnthropicKeyEnc = enc
	tk := agentTask(t, map[string]string{"docs/using-tasks.md": bigDoc()})
	spec := PlanSubtask{ID: "s1", Title: "Change the sentence", Files: []string{"docs/using-tasks.md"}, Instructions: bigDocAsk}
	tk.Plan.Subtasks, tk.Subtasks = []PlanSubtask{spec}, []*SubtaskState{{ID: "s1", Status: "running"}}
	if err := c.plannerWritesSubtask(shortCtx(t), tk, spec); err != nil {
		t.Fatal(err)
	}
	if got := textAt(filepath.Join(tk.repoDir(), "docs/using-tasks.md")); got != bigDocDone() || len(limits) != 2 || limits[0] != editOut || limits[1] != editOut {
		t.Errorf("%d bytes, limits %v", len(got), limits)
	}
}
