package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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
	more, _ := moreFiles(repo, "", bigDocAsk, []string{"main.go"}, 4000, 4000, 0)
	for name, got := range map[string]string{
		"planner":            plannerFiles(repo, 24000, bigDocAsk) + more,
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

// A plan that wrongly says a file is to be written anew switches no guard off: this one came from a local planner, was
// approved through the API, and left 73 of 818 lines.
func TestAPlanCannotExcuseALoss(t *testing.T) {
	for name, ctxSize := range map[string]int{"seen in part": 16384, "seen whole": 262144} {
		t.Run(name, func(t *testing.T) {
			r := bigDocRig(t)
			r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: ctxSize}
			r.task.Plan.Rewrite = []string{"docs/using-tasks.md"}
			var limits []int
			r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
				limits = append(limits, spec.Params.MaxTokens)
				if len(limits) == 1 {
					return &InferenceOutput{Text: "<<<FILE docs/using-tasks.md>>>\n# Using", FinishReason: "length"}, nil
				}
				return &InferenceOutput{Text: "<<<FILE docs/using-tasks.md>>>\n# Using tasks\n" + strings.Repeat("Something made up.\n", 72) + "<<<END>>>", FinishReason: "stop"}, nil
			}
			err := r.c.runSubtask(shortCtx(t), r.task, r.spec, "n1")
			if ctxSize == 16384 && (err == nil || r.doc() != bigDoc()) {
				t.Errorf("%v: %d lines", err, strings.Count(r.doc(), "\n"))
			}
			if slices.Max(limits) > limits[0] {
				t.Errorf("a cut-off answer got more room: %v", limits)
			}
			if r.doc() == bigDoc() {
				return
			}
			r.c.noteLosses(r.task) // the model insisted: a person looks
			if len(r.task.Losses) != 1 || !strings.Contains(resultText(r.task), "Look at this first: docs/using-tasks.md lost 821") {
				t.Errorf("no word about it: %s", resultText(r.task))
			}
		})
	}
}

// A big file that the request asks to write anew is not held to edits, by a model that is shown all of it.
func TestABigFileCanBeWrittenAnew(t *testing.T) {
	for _, ctxSize := range []int{16384, 262144} {
		r := bigDocRig(t)
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: ctxSize}
		r.task.Plan.Rewrite = []string{"docs/using-tasks.md"}
		r.task.Messages[0].Text = "Rewrite docs/using-tasks.md from scratch, much shorter."
		r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
			return &InferenceOutput{Text: "<<<FILE docs/using-tasks.md>>>\n# New\n<<<END>>>", FinishReason: "stop"}, nil
		}
		err := r.c.runSubtask(shortCtx(t), r.task, r.spec, "n1")
		if ctxSize == 16384 {
			if err == nil || !strings.Contains(err.Error(), "larger context") || r.doc() != bigDoc() {
				t.Errorf("a model that saw a part wrote it anew: %v", err)
			}
			continue
		}
		if err != nil || r.doc() != "# New\n" {
			t.Errorf("%v: %d bytes", err, len(r.doc()))
		}
		r.c.noteLosses(r.task)
		if len(r.task.Losses) != 0 || !strings.Contains(resultText(r.task), "Written anew, as you asked: docs/using-tasks.md lost 821") {
			t.Errorf("result: %s", resultText(r.task))
		}
	}
}

func TestAsksRewrite(t *testing.T) {
	for request, want := range map[string]bool{
		"Rewrite docs/guide.md":                                                true,
		"Please rewrite the whole of `docs/guide.md`.":                         true,
		"write guide.md from scratch":                                          true,
		"Add a test. Then shorten the guide to one page.":                      true,
		"Can you rewrite the whole guide.md file?":                             true,
		"I want you to condense docs/guide.md":                                 true,
		"In guide.md there is too much. Rewrite guide.md.":                     true,
		"- fix main.go\n- rewrite guide.md":                                    true,
		"In guide.md everything is old, rewrite the whole file":                true,
		"Make guide.md much shorter":                                           true,
		"Rewrite notes.md and guide.md":                                        true,
		"Shorten the guide.md intro to two sentences":                          false,
		"Shorten the guide.md file header":                                     false,
		"Replace guide.md line 12 with a link":                                 false,
		"Translate the guide.md title into German":                             false,
		"Rewrite the guide section about installing":                           false,
		"Replace the file path in line 3 of guide.md":                          false,
		"Fix the bug where the tool fails to rewrite guide.md":                 false,
		"In guide.md replace 'rewrite guide.md' with 'edit guide.md'":          false,
		"Fix the typo in line 3 rather than rewriting guide.md":                false,
		"I don't want you to ever rewrite guide.md":                            false,
		"Don't rewrite the whole file, just shorten the guide.md intro":        false,
		"Rewrite ./docs/guide.md":                                              true,
		"Let's rewrite both notes.md and guide.md":                             true,
		"Translate guide.md to German":                                         true,
		"Replace guide.md with guide.txt in the links":                         false,
		"Replace guide.md and main.go references to v1 with v2":                false,
		"Trim guide.md to 80 columns":                                          false,
		"Summarize guide.md into SUMMARY.md":                                   false,
		"rewrite guide.md, section 2 only":                                     false,
		"Rewrite guide.md - only the first paragraph":                          false,
		"Make the guide and the code agree, shorter names are fine":            false,
		"Rewrite guide.md\n\nActually just improve the intro of guide.md":      false,
		"Rewrite guide.md\n\ndon't do it after all":                            false,
		"rewrite guide.md\n\nJust the intro.":                                  false,
		"rewrite guide.md\n\nAdd a test for the parser. Run it too.":           true,
		"Shorten guide.md to about 40 lines":                                   true,
		"Rewrite guide.md lines 10 to 20.":                                     false,
		"Translate guide.md lines 5 to 9 to English":                           false,
		"Rewrite guide.md page 2":                                              false,
		"Fix the typo in the heading. You shouldn't need to rewrite guide.md.": false,
		"I'd hate for you to rewrite guide.md.":                                false,
		"Rewrite guide.md. Just the intro.":                                    false,
		"Rewrite guide.md. I mean the second paragraph.":                       false,
		"Rewrite guide.md... well, the first paragraph":                        false,
		"rewrite guide.md e.g. the intro":                                      false,
		"Please replace guide.md\nwith guide.txt in the links section.":        false,
		"Could you shorten guide.md\nby removing the duplicate badge line":     false,
		"":                     false,
		"Rewrite guide.md? No": false,
		"Rewrite guide.md? No, only fix the typo": false,
		"rewrite this file":                       false,
		bigDocAsk:                                 false,
		"Change one sentence in guide.md, change nothing else.":             false,
		"Rewrite the sentence about zip in guide.md":                        false,
		"Rewrite the intro of docs/guide.md":                                false,
		"Rewrite docs/guide.md but leave the rest unchanged":                false,
		"Do not rewrite guide.md":                                           false,
		"In guide.md replace \"rewrite guide.md\" by \"edit guide.md now\"": false,
		"Rewrite other.md. Fix the typo in guide.md.":                       false,
		"Replace the word cat with dog in guide.md":                         false,
		"Fix guide.md without rewriting the file":                           false,
		"Improve guide.md":                                                  false,
	} {
		if got := asksRewrite(request, "docs/guide.md", false); got != want {
			t.Errorf("%q: %v", request, got)
		}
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

// Only the person's own words ask for a rewrite: not a planner's question, nor a request that a model wrote. A plan that
// runs again is judged by the newest request, not by the task's first one.
func TestWhoseWordsAskForARewrite(t *testing.T) {
	rewrite := TaskMessage{Role: "user", Kind: "text", Text: "Rewrite guide.md from scratch", Round: 1}
	typo := TaskMessage{Role: "user", Kind: "text", Text: "Fix a typo in guide.md", Round: 1}
	model, second := rewrite, rewrite
	model.LimitURLs, second.Round = true, 2
	typo2 := typo
	typo2.Round = 2
	for name, tc := range map[string]struct {
		msgs []TaskMessage
		mcp  bool
		want int
	}{
		"own request":        {[]TaskMessage{rewrite}, false, 1},
		"a model's request":  {[]TaskMessage{model}, false, 0},
		"over MCP":           {[]TaskMessage{rewrite}, true, 0},
		"run again":          {[]TaskMessage{typo, second}, false, 1},
		"the first is over":  {[]TaskMessage{rewrite, typo2}, false, 0},
		"a planner's asking": {[]TaskMessage{typo, {Role: "user", Kind: "answers", Text: "Rewrite guide.md from scratch → No", Own: "No", LimitURLs: true, Round: 1}}, false, 0},
		"taken back":         {[]TaskMessage{rewrite, {Role: "user", Kind: "steer", Text: "don't rewrite it after all", Round: 1}}, false, 0},
		"an edited answer":   {[]TaskMessage{typo, {Role: "user", Kind: "answers", Text: "Rewrite guide.md from scratch", Mixed: true, Round: 1}}, false, 0},
		"a chosen answer":    {[]TaskMessage{typo, {Role: "user", Kind: "answers", Text: "How? → Rewrite guide.md", Own: "Rewrite guide.md", LimitURLs: true, Round: 1}}, false, 1},
	} {
		tk := &Task{Prompt: "Rewrite guide.md", Round: 3, Messages: tc.msgs, MCPSteered: tc.mcp, Plan: &Plan{Rewrite: []string{"guide.md"}}}
		if got := len(tk.askedPlan().Rewrite); got != tc.want {
			t.Errorf("%s: %d", name, got)
		}
	}
}

// A schedule approves its own plan, so a big file that it deletes unasked waits for the person.
func TestUnaskedDeletes(t *testing.T) {
	r := bigDocRig(t)
	for _, del := range []string{"docs/using-tasks.md", "docs"} {
		p := &Plan{Delete: []string{del, "gone.md"}}
		for ask, want := range map[string]int{"Update the docs": 1, "Clearly date the dropdown": 1, "Remove docs that nobody needs": 0} {
			r.task.Messages[0].Text = ask
			if got := r.task.unaskedDeletesLocked(p); len(got) != want {
				t.Errorf("%s, %s: %v", del, ask, got)
			}
		}
	}
}

// The last resort is a local planner that writes the file itself: the same rules hold for it, and passed tests say nothing
// about what is gone (2,912 lines came back as 300, "Tests passed").
func TestALocalPlannerThatTakesOverIsGuarded(t *testing.T) {
	for name, ctxSize := range map[string]int{"seen in part": 16384, "seen whole": 262144} {
		r := bigDocRig(t)
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: ctxSize}
		r.task.Planner, r.task.TestStatus = "node:n1", "passed"
		r.task.Plan.Rewrite = []string{"docs/using-tasks.md"}
		r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
			return &InferenceOutput{Text: "<<<FILE docs/using-tasks.md>>>\n# Using tasks\n" + strings.Repeat("Something made up.\n", 90) + "<<<END>>>", FinishReason: "stop"}, nil
		}
		err := r.c.plannerWritesSubtask(shortCtx(t), r.task, r.spec)
		if r.doc() == bigDoc() {
			if err == nil {
				t.Errorf("%s: counts as done", name)
			}
			continue
		}
		if ctxSize == 16384 {
			t.Errorf("%s: %d lines left", name, strings.Count(r.doc(), "\n"))
		}
		r.c.noteLosses(r.task)
		if len(r.task.Losses) != 1 || !strings.Contains(resultText(r.task), "Look at this first") {
			t.Errorf("%s: no word about it: %s", name, resultText(r.task))
		}
	}
}
