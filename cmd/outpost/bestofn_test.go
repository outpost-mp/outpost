package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBonEligible(t *testing.T) {
	hard := PlanSubtask{Difficulty: "hard"}
	normal := PlanSubtask{Difficulty: "normal"}
	inv := PlanSubtask{Difficulty: "hard", Kind: "investigate"}
	cases := []struct {
		mode string
		s    PlanSubtask
		want bool
	}{
		{bonOff, hard, false}, {bonHard, hard, true}, {bonHard, normal, false},
		{bonAll, normal, true}, {bonAll, inv, false}, {bonHard, inv, false},
	}
	for _, tc := range cases {
		if got := bonEligible(tc.mode, tc.s); got != tc.want {
			t.Errorf("%s/%s/%s: got %v", tc.mode, tc.s.Difficulty, tc.s.Kind, got)
		}
	}
	if normBestOf("") != bonHard || normBestOf("OFF") != bonOff || normBestOf("junk") != bonHard {
		t.Error("normBestOf defaults")
	}
}

func TestPickExtraNodes(t *testing.T) {
	ns := func(specs ...nodeScore) []nodeScore { return specs }
	if got := pickExtraNodes(ns(nodeScore{ID: "a", Tier: 3}), ns(nodeScore{ID: "a", Tier: 3})); got != nil {
		t.Errorf("one idle node must not start extras: %v", got)
	}
	four := ns(
		nodeScore{ID: "small", Tier: 1, Speed: 50}, nodeScore{ID: "big", Tier: 3, Speed: 10},
		nodeScore{ID: "mid", Tier: 2, Speed: 20}, nodeScore{ID: "mid2", Tier: 2, Speed: 30})
	got := pickExtraNodes(four, four)
	if strings.Join(got, ",") != "big,mid2" {
		t.Errorf("got %v, want the two strongest", got)
	}
	if got := pickExtraNodes(ns(nodeScore{ID: "a"}, nodeScore{ID: "b"}), ns(nodeScore{ID: "a"}, nodeScore{ID: "b"})); len(got) != 2 {
		t.Errorf("two idle nodes: %v", got)
	}
	if got := pickExtraNodes(four, four[:1]); strings.Join(got, ",") != "small" {
		t.Errorf("one of several idle nodes has room: %v", got)
	}
}

func TestSyntaxCommands(t *testing.T) {
	files := map[string]string{"b.js": "", "a.py": "", "c.go": "", "d.json": "{}", "README.md": "x"}
	cmds, bad := syntaxCommands(files, "linux")
	if bad != "" {
		t.Fatal(bad)
	}
	want := `python3 -m py_compile 'a.py'|node --check 'b.js'|gofmt -e -l 'c.go'`
	if strings.Join(cmds, "|") != want {
		t.Errorf("cmds = %q", strings.Join(cmds, "|"))
	}
	if cmds, _ := syntaxCommands(map[string]string{"a.py": ""}, "windows"); cmds[0] != `python -m py_compile "a.py"` {
		t.Errorf("windows: %v", cmds)
	}
	if _, bad := syntaxCommands(map[string]string{"x.json": "{nope"}, "linux"); !strings.Contains(bad, "x.json") {
		t.Errorf("bad json not caught: %q", bad)
	}
}

func TestParseJudge(t *testing.T) {
	idx, reason, ok := parseJudge("<<<PICK B>>>\nREASON: B handles the empty list.", 3)
	if !ok || idx != 1 || reason != "B handles the empty list." {
		t.Errorf("got %d %q %v", idx, reason, ok)
	}
	if _, _, ok := parseJudge("<<<PICK D>>>", 3); ok {
		t.Error("a letter past the last candidate must be rejected")
	}
	if _, _, ok := parseJudge("I like the second one", 3); ok {
		t.Error("no pick must be rejected")
	}
	if idx, _, ok := parseJudge("<<<pick a>>>", 2); !ok || idx != 0 {
		t.Error("lower case pick")
	}
}

// bonRig is a controller with fake nodes that answer inference from a map.
type bonRig struct {
	c      *Controller
	task   *Task
	spec   PlanSubtask
	mu     sync.Mutex
	judged int
	answer func(node string) string // the file each node writes
	pick   string                   // what the judge says
}

func newBonRig(t *testing.T, nodes map[string]string) *bonRig {
	t.Helper()
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{},
		models: map[string]*ModelRec{}, pipelines: map[string]*pipeline{}}
	endWorkAtCleanup(t, c)
	for id, model := range nodes {
		c.liveLocked(id).conn = &nodeConn{}
		c.liveLocked(id).hb = &Heartbeat{InferenceRdy: true, LoadedModel: model}
		c.nodes[id] = &NodeRec{ID: id, Name: id, Bench: &NodeBench{Model: model, TokPerSec: 10}}
	}
	dir := filepath.Join(c.tasksDir(), "t1")
	os.MkdirAll(dir, 0o755)
	spec := PlanSubtask{ID: "s1", Title: "dice", Files: []string{"dice.py"}, Instructions: "write roll()", Difficulty: "hard"}
	tk := &Task{ID: "t1", Title: "demo", dir: dir, Plan: &Plan{Subtasks: []PlanSubtask{spec}}, Subtasks: []*SubtaskState{{ID: "s1", Status: "running"}}}
	r := &bonRig{c: c, task: tk, spec: spec, pick: "<<<PICK B>>>\nREASON: B has the edge cases."}
	r.answer = func(node string) string { return "code from " + node + "\n" }
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if spec.Messages[0].Content == judgeSystem {
			r.mu.Lock()
			r.judged++
			r.mu.Unlock()
			return &InferenceOutput{Text: r.pick, TokensPerSec: 5}, nil
		}
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\n" + r.answer(node) + "<<<END>>>", OutputTokens: 10, TokensPerSec: 20}, nil
	}
	return r
}

func (r *bonRig) written(t *testing.T) string {
	b, err := os.ReadFile(filepath.Join(r.task.repoDir(), "dice.py"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (r *bonRig) logs() string {
	var b strings.Builder
	for _, e := range r.task.Events {
		b.WriteString(e.Text + "\n")
	}
	return b.String()
}

// Three nodes write the subtask, the judge picks the second candidate.
func TestRunBestOfJudgePicks(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "mid-14b", "n3": "mid-14b"})
	c := r.c
	if !c.tryReserve("n1") || !c.tryReserve("n2") || !c.tryReserve("n3") {
		t.Fatal("reserve")
	}
	g := &bonGroup{}
	c.launchExtras(context.Background(), r.task, g, r.spec, []string{"n2", "n3"})
	endCopiesAtCleanup(t, g)
	win, err := c.runBestOf(context.Background(), r.task, r.spec, "n1", g, func() { c.releaseNode("n1") })
	if err != nil {
		t.Fatal(err)
	}
	if win != "n2" || r.written(t) != "code from n2\n" {
		t.Fatalf("winner %s, file %q (candidate B is the first extra, n2 or n3)", win, r.written(t))
	}
	if r.judged != 1 {
		t.Errorf("judge asked %d times", r.judged)
	}
	if st := r.task.subtask("s1"); !strings.Contains(st.BestOf, "n2 won") || !strings.Contains(st.BestOf, "B has the edge cases") || st.Node != "n2" {
		t.Errorf("state: %+v", st)
	}
	if !strings.Contains(r.logs(), "best of 3") {
		t.Errorf("log should say who won:\n%s", r.logs())
	}
	for id, want := range map[string]string{"n1": "0", "n2": "1", "n3": "0"} {
		if got := c.nodes[id].Copies.Results; got != want {
			t.Errorf("%s: copy record %q, want %q", id, got, want)
		}
	}
	for _, id := range []string{"n1", "n2", "n3"} {
		if c.isReserved(id) {
			t.Errorf("%s still reserved", id)
		}
	}
}

// A candidate whose syntax check fails is dropped; the survivor wins without a judge.
func TestRunBestOfDropsFailedSyntax(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "mid-14b", "n3": "mid-14b"})
	c := r.c
	c.nodes["n3"].ExecEnabled = true
	c.nodes["n3"].Hello = &Hello{OS: "linux", Tools: []ToolInfo{{Name: "python"}}}
	r.spec.Files = []string{"dice.py"}
	r.answer = func(node string) string {
		if node == "n1" || node == "n2" {
			return "def roll(:  # SYNTAXERR\n"
		}
		return "def roll():\n    return 4\n"
	}
	var checked []string
	c.execStub = func(ctx context.Context, node string, argv []string, inputs []FileEntry) (*ExecOutput, error) {
		if node != "n3" {
			t.Errorf("syntax check ran on %s, want the exec node", node)
		}
		checked = append(checked, argv[len(argv)-1])
		d, _ := decodeInline(inputs[0])
		if strings.Contains(d, "SYNTAXERR") {
			return &ExecOutput{ExitCode: 1, StderrTail: "SyntaxError: invalid syntax"}, nil
		}
		return &ExecOutput{}, nil
	}
	c.tryReserve("n1")
	c.tryReserve("n2")
	c.tryReserve("n3")
	g := &bonGroup{}
	c.launchExtras(context.Background(), r.task, g, r.spec, []string{"n2", "n3"})
	endCopiesAtCleanup(t, g)
	win, err := c.runBestOf(context.Background(), r.task, r.spec, "n1", g, func() { c.releaseNode("n1") })
	if err != nil {
		t.Fatal(err)
	}
	if win != "n3" || r.written(t) != "def roll():\n    return 4\n" {
		t.Fatalf("winner %s file %q", win, r.written(t))
	}
	if r.judged != 0 {
		t.Error("a single survivor needs no judge")
	}
	if len(checked) != 3 || !strings.Contains(checked[0], "py_compile") {
		t.Errorf("checks: %v", checked)
	}
	if lg := r.logs(); !strings.Contains(lg, "dropped") || !strings.Contains(lg, "the only copy that passed") {
		t.Errorf("log:\n%s", lg)
	}
}

// If the judge cannot answer, the copy from the strongest node is kept.
func TestRunBestOfJudgeGarbage(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "tiny-3b", "n3": "tiny-3b"})
	r.pick = "no idea"
	c := r.c
	c.tryReserve("n1")
	c.tryReserve("n2")
	c.tryReserve("n3")
	g := &bonGroup{}
	c.launchExtras(context.Background(), r.task, g, r.spec, []string{"n2", "n3"})
	endCopiesAtCleanup(t, g)
	win, err := c.runBestOf(context.Background(), r.task, r.spec, "n1", g, func() { c.releaseNode("n1") })
	if err != nil || win != "n1" || r.written(t) != "code from n1\n" {
		t.Fatalf("win %s err %v file %q", win, err, r.written(t))
	}
}

// With no extra copies running, the primary's result is written as before.
func TestRunBestOfAlone(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	c := r.c
	c.tryReserve("n1")
	win, err := c.runBestOf(context.Background(), r.task, r.spec, "n1", &bonGroup{}, func() { c.releaseNode("n1") })
	if err != nil || win != "n1" || r.written(t) != "code from n1\n" || r.judged != 0 {
		t.Fatalf("win %s err %v", win, err)
	}
	if r.task.subtask("s1").BestOf != "" {
		t.Error("no best-of note without extra copies")
	}
}

// A scheduler that needs a node cancels the extra copies; they free the node and
// the primary still finishes with its own result.
func TestCancelExtrasFreesNodes(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "mid-14b", "n3": "mid-14b"})
	c := r.c
	started := make(chan string, 2)
	base := c.inferStub
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if node == "n2" || node == "n3" {
			started <- node
			<-ctx.Done() // slow extra copy
			return nil, ctx.Err()
		}
		return base(ctx, node, spec)
	}
	c.tryReserve("n1")
	c.tryReserve("n2")
	c.tryReserve("n3")
	g := &bonGroup{}
	c.launchExtras(context.Background(), r.task, g, r.spec, []string{"n2", "n3"})
	endCopiesAtCleanup(t, g)
	<-started
	<-started
	if n := c.cancelExtras(r.task, g, "s1", 1, nil); n != 1 {
		t.Fatalf("cancelled %d, want 1", n)
	}
	deadline := time.Now().Add(testPatience)
	for len(g.running()) != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(g.running()) != 1 {
		t.Fatalf("running extras = %d, want 1 after cancelling one", len(g.running()))
	}
	if c.cancelExtras(r.task, g, "s1", 0, func(string) bool { return false }) != 0 {
		t.Error("a copy on a node that helps nobody was stopped")
	}
	if c.cancelExtras(r.task, g, "s1", 0, nil) != 1 {
		t.Fatal("cancel the rest")
	}
	win, err := c.runBestOf(context.Background(), r.task, r.spec, "n1", g, func() { c.releaseNode("n1") })
	if err != nil || win != "n1" || r.written(t) != "code from n1\n" {
		t.Fatalf("win %s err %v", win, err)
	}
	for _, id := range []string{"n1", "n2", "n3"} {
		if c.isReserved(id) {
			t.Errorf("%s still reserved", id)
		}
	}
}

// A primary that is requeued takes the extra copies down with it.
func TestRunBestOfRequeue(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "mid-14b", "n3": "mid-14b"})
	c := r.c
	base := c.inferStub
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if node == "n1" {
			return nil, &ErrInfo{Code: "inference_unavailable"}
		}
		if node != "" && spec.Messages[0].Content != judgeSystem {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return base(ctx, node, spec)
	}
	c.tryReserve("n1")
	c.tryReserve("n2")
	c.tryReserve("n3")
	g := &bonGroup{}
	c.launchExtras(context.Background(), r.task, g, r.spec, []string{"n2", "n3"})
	endCopiesAtCleanup(t, g)
	_, err := c.runBestOf(context.Background(), r.task, r.spec, "n1", g, func() { c.releaseNode("n1") })
	if err != errRequeue {
		t.Fatalf("err = %v, want errRequeue", err)
	}
	deadline := time.Now().Add(testPatience)
	for (c.isReserved("n2") || c.isReserved("n3")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if c.isReserved("n2") || c.isReserved("n3") {
		t.Error("extras should have been cancelled and released")
	}
	if _, err := os.Stat(filepath.Join(r.task.repoDir(), "dice.py")); err == nil {
		t.Error("nothing should be written")
	}
}

func TestSettingsBestOfN(t *testing.T) {
	c := &Controller{}
	if c.bestOfMode() != bonHard {
		t.Error("default is hard subtasks")
	}
	c.settings.BestOfN = "off"
	if c.bestOfMode() != bonOff || c.settingsView()["best_of_n"] != "off" {
		t.Error("off")
	}
}

func decodeInline(f FileEntry) (string, error) {
	b, err := base64.StdEncoding.DecodeString(f.InlineB64)
	return string(b), err
}

// The candidates are kept for the comparison view, and the owner can pick another one.
func TestBestOfKeptAndPicked(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "mid-14b", "n3": "mid-14b"})
	c := r.c
	c.tasks = map[string]*Task{"t1": r.task}
	c.tryReserve("n1")
	c.tryReserve("n2")
	c.tryReserve("n3")
	g := &bonGroup{}
	c.launchExtras(context.Background(), r.task, g, r.spec, []string{"n2", "n3"})
	endCopiesAtCleanup(t, g)
	if _, err := c.runBestOf(context.Background(), r.task, r.spec, "n1", g, func() { c.releaseNode("n1") }); err != nil {
		t.Fatal(err)
	}
	st := r.task.subtask("s1")
	if st.BestOfN != 3 || st.BestOfRound != 1 {
		t.Fatalf("subtask %+v", st)
	}

	view := func() bonView {
		req := httptest.NewRequest("GET", "/api/tasks/t1/subtasks/s1/bestof", nil)
		req.SetPathValue("id", "t1")
		req.SetPathValue("sid", "s1")
		rr := httptest.NewRecorder()
		c.handleBestOfView(rr, req)
		if rr.Code != 200 {
			t.Fatalf("view %d %s", rr.Code, rr.Body)
		}
		var v struct {
			bonRecord
			Current string `json:"current"`
			CanPick bool   `json:"can_pick"`
		}
		json.Unmarshal(rr.Body.Bytes(), &v)
		return bonView{bonRecord: &v.bonRecord, Current: v.Current, CanPick: v.CanPick}
	}
	v := view()
	if len(v.Cands) != 3 || v.Winner != "B" || v.Current != "B" || v.Reason != "B has the edge cases." || v.Judge == "" || v.CanPick {
		t.Fatalf("view %+v", v)
	}
	if v.Cands[0].Files["dice.py"] != "code from n1\n" {
		t.Fatalf("candidate A %+v", v.Cands[0])
	}

	pick := func(label string) int {
		req := httptest.NewRequest("POST", "/api/tasks/t1/subtasks/s1/bestof", strings.NewReader(`{"label":"`+label+`"}`))
		req.SetPathValue("id", "t1")
		req.SetPathValue("sid", "s1")
		rr := httptest.NewRecorder()
		c.handleBestOfPick(rr, req)
		return rr.Code
	}
	r.task.Status = "running"
	if code := pick("C"); code != 409 {
		t.Fatalf("pick while running: %d", code)
	}
	r.task.Status = "done"
	if code := pick("Z"); code != 400 {
		t.Fatalf("unknown label: %d", code)
	}
	if code := pick("c"); code != 200 {
		t.Fatalf("pick: %d", code)
	}
	want := v.Cands[2].Files["dice.py"]
	if r.written(t) != want {
		t.Fatalf("file %q, want %q", r.written(t), want)
	}
	if v := view(); v.Picked != "C" || v.Current != "C" || !v.CanPick {
		t.Fatalf("after pick %+v", v)
	}
	if st := r.task.subtask("s1"); st.Node != v.Cands[2].Node || !strings.Contains(st.BestOf, "you picked") {
		t.Fatalf("subtask after pick %+v", st)
	}
	// Editing the file afterwards means no version matches.
	os.WriteFile(filepath.Join(r.task.repoDir(), "dice.py"), []byte("edited\n"), 0o644)
	if v := view(); v.Current != "" {
		t.Fatalf("current after edit %q", v.Current)
	}
}

func TestSyntaxCommandsQuoteNames(t *testing.T) {
	cmds, _ := syntaxCommands(map[string]string{"$(touch x).py": "", "it's.py": ""}, "linux")
	got := strings.Join(cmds, "|")
	if !strings.Contains(got, `'$(touch x).py'`) || !strings.Contains(got, `'it'\''s.py'`) {
		t.Errorf("names not single-quoted: %q", got)
	}
	// On Windows a name with a shell character is left unchecked rather than quoted wrongly.
	if cmds, _ := syntaxCommands(map[string]string{"$(x).py": "", "ok.py": ""}, "windows"); len(cmds) != 1 || !strings.Contains(cmds[0], `"ok.py"`) {
		t.Errorf("windows: %v", cmds)
	}
}

// TK-5: with a copy dropped by the syntax check the pool has gaps (B and C);
// the judge's letter names a version, it is not a position in the pool.
func TestJudgePickIsMatchedByLabel(t *testing.T) {
	b, cc := &bonCand{node: "nb", label: "B"}, &bonCand{node: "nc", label: "C"}
	pool := []*bonCand{b, cc}
	if win, reason, ok := judgedCandidate("<<<PICK B>>>\nREASON: B is right.", pool); !ok || win != b || reason != "B is right." {
		t.Fatalf("PICK B gave %+v %q %v", win, reason, ok)
	}
	if win, _, ok := judgedCandidate("<<<PICK C>>>", pool); !ok || win != cc {
		t.Fatalf("PICK C gave %+v %v", win, ok)
	}
	if _, _, ok := judgedCandidate("<<<PICK A>>>", pool); ok {
		t.Fatal("A was dropped and must not be picked")
	}
}

// endCopiesAtCleanup stops the spare copies and waits for them: a round that is stopped does not, and a copy still
// writes to its task's log.
func endCopiesAtCleanup(t *testing.T, g *bonGroup) {
	t.Cleanup(func() {
		g.mu.Lock()
		copies := slices.Clone(g.extras)
		g.mu.Unlock()
		for _, e := range copies {
			e.cancel()
			waitChan(t, e.done, "a spare copy to end")
		}
	})
}

// An older Node.js takes a .js file for CommonJS unless a package.json says otherwise, and refused right ES modules.
func TestSyntaxCheckOfESModules(t *testing.T) {
	for code, module := range map[string]bool{
		"import { a } from 'x';": true, "import fs from 'fs'": true, "import 'x'": true, "import * as a from 'x'": true, "x()\n  export const a = 1": true, "export{a}": true, "export default 1": true,
		"const a = require('x')": false, "import('x').then(f)": false, "important = 1": false, "exports.a = 1": false, "// TODO": false,
	} {
		if got := checkFiles(map[string]string{"web/a.js": code})["web/package.json"]; (got != "") != module {
			t.Errorf("%q: package.json %q", code, got)
		}
	}
	if got := checkFiles(map[string]string{"a.mjs": "import 'x'", "b.py": "import x"}); len(got) != 2 {
		t.Error(got)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no Node.js here")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh here, as on a Windows without Git's: the stand-in node is a Linux one")
	}
	const strictNode = "--no-experimental-detect-module"
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	r.c.nodes["n1"].ExecEnabled = true
	r.c.nodes["n1"].Hello = &Hello{OS: "linux", Tools: []ToolInfo{{Name: "node"}}}
	r.c.execStub = func(ctx context.Context, _ string, argv []string, in []FileEntry) (*ExecOutput, error) {
		dir := t.TempDir()
		for _, f := range in {
			s, _ := decodeInline(f)
			writeAt(t, filepath.Join(dir, f.Path), s)
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir, cmd.WaitDelay = dir, time.Second
		if exec.Command("node", strictNode, "--version").Run() == nil { // newer versions look at the code: as strict as v18
			cmd.Env = append(os.Environ(), "NODE_OPTIONS="+strictNode)
		}
		b, _ := cmd.CombinedOutput()
		return &ExecOutput{ExitCode: cmd.ProcessState.ExitCode(), StderrTail: string(b)}, nil
	}
	for code, want := range map[string]bool{"import a from 'x';\nexport const b = a;\n": true, "const a = require('x');\nmodule.exports = a;\n": true, "import a from 'x';\nexport const b = (;\n": false, "function (\n": false} {
		cd := &bonCand{res: &subtaskResult{files: map[string]string{"src/dice.js": code}}}
		if ok, why := r.c.syntaxCheck(context.Background(), r.task, r.spec, cd); ok != want {
			t.Errorf("%q: %v %s", code, ok, why)
		}
	}
}

// A slow judge is given up on: its node is released and the strongest node's copy is kept.
func TestBestOfGivesUpOnASlowJudge(t *testing.T) {
	old := bonJudgeMin
	bonJudgeMin = 50 * time.Millisecond
	defer func() { bonJudgeMin = old }()
	r := newBonRig(t, map[string]string{"n1": "coder-30b", "n2": "coder-3b", "n3": "coder-3b"})
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	cands := []*bonCand{
		{node: "n2", label: "A", res: &subtaskResult{files: map[string]string{"dice.py": "a\n"}}},
		{node: "n1", label: "B", res: &subtaskResult{files: map[string]string{"dice.py": "b\n"}}},
	}
	win, why, judge := r.c.judgeCandidates(shortCtx(t), r.task, r.spec, cands, judgeTime(0))
	if win != cands[1] || judge != "" || !strings.Contains(why, "the judge took longer than") {
		t.Errorf("%+v %q %q", win, why, judge)
	}
	for _, n := range []string{"n1", "n2", "n3"} {
		if r.c.isReserved(n) {
			t.Error("still held:", n)
		}
	}
	if judgeTime(time.Hour) != 3*time.Hour {
		t.Error("a slow cluster's judge gets longer")
	}
}
