package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests that mutation testing (testing/mutate) showed were missing for trying a model on old questions, drafting a
// project's instructions, telling test files and outside paths apart, and scripts in a chat.

func TestWhichQuestionsAreTriedAgain(t *testing.T) {
	c := chatController(t)
	now := time.Now()
	n := 0
	put := func(id string, f func(ch *Chat, q, a *ChatMsg)) {
		n++
		ch := &Chat{ID: id, Title: strings.Repeat(id, 60), Owner: "uB", Updated: now.Add(-time.Duration(n) * time.Minute), Messages: []ChatMsg{{Role: "user", Text: " about " + id + " "}, {Role: "assistant", Text: "answer " + id, Model: "old", TPS: 2}}}
		if f != nil {
			f(ch, &ch.Messages[0], &ch.Messages[1])
		}
		c.chats[id] = ch
	}
	for name, f := range map[string]func(ch *Chat, q, a *ChatMsg){
		"archived": func(ch *Chat, q, a *ChatMsg) { ch.Archived = true }, "stash": func(ch *Chat, q, a *ChatMsg) { ch.Stashes = []string{"s"} },
		"connector": func(ch *Chat, q, a *ChatMsg) { ch.Connectors = []string{"x"} }, "ran": func(ch *Chat, q, a *ChatMsg) {
			ch.Messages = append([]ChatMsg{{Runs: make([]CodeRun, 1)}}, ch.Messages...)
		},
		"empty": func(ch *Chat, q, a *ChatMsg) { q.Text = " " }, "long": func(ch *Chat, q, a *ChatMsg) { q.Text = strings.Repeat("é", tryoutPromptMax+1) },
		"auto": func(ch *Chat, q, a *ChatMsg) { q.Auto = "x" }, "from": func(ch *Chat, q, a *ChatMsg) { q.From = "x" }, "reply": func(ch *Chat, q, a *ChatMsg) { q.ReplyTo = "x" },
		"picture": func(ch *Chat, q, a *ChatMsg) { q.Images = []string{"x"} }, "docs": func(ch *Chat, q, a *ChatMsg) { q.Docs = make([]DocInfo, 1) },
		"no answer": func(ch *Chat, q, a *ChatMsg) { a.Text = " " }, "outside": func(ch *Chat, q, a *ChatMsg) { a.Outside = true }, "command": func(ch *Chat, q, a *ChatMsg) { a.Cmd = "x" },
		"searched": func(ch *Chat, q, a *ChatMsg) { a.Research = &ResearchRun{} }, "alone": func(ch *Chat, q, a *ChatMsg) { ch.Messages = ch.Messages[:1] }, "none": func(ch *Chat, q, a *ChatMsg) { ch.Messages = nil },
	} {
		put(name, f)
	}
	put("first", nil)
	put("edge", func(ch *Chat, q, a *ChatMsg) { q.Text = strings.Repeat("é", tryoutPromptMax) })
	// The last question that has an answer counts, not one still being answered.
	put("open", func(ch *Chat, q, a *ChatMsg) { ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: "new"}) })
	put("last", func(ch *Chat, q, a *ChatMsg) {
		ch.Messages = append(ch.Messages, ChatMsg{Role: "user", Text: "newer"}, ChatMsg{Role: "assistant", Text: "yes"})
	})
	items := c.tryoutPrompts("uB", 9)
	var got []string
	for _, it := range items {
		got = append(got, fmt.Sprintf("%.12s", it.Prompt))
	}
	if !slices.Equal(got, []string{"about first", strings.Repeat("é", 12), "about open", "newer"}) {
		t.Errorf("%q", got)
	}
	if it := items[0]; it.Original != (TryoutSide{Model: "old", Text: "answer first", TPS: 2}) || it.Candidate.Status != "waiting" || len(it.Title) > 90 {
		t.Errorf("%+v", it)
	}
	if got := c.tryoutPrompts("uB", 2); len(got) != 2 {
		t.Errorf("%d", len(got))
	}
}

func TestTryingAModelStopsAndFails(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	now := time.Now()
	for i := range 12 {
		id := fmt.Sprintf("q%02d", i)
		c.chats[id] = &Chat{ID: id, Owner: "uB", Updated: now.Add(-time.Duration(i) * time.Minute), Messages: []ChatMsg{{Role: "user", Text: id}, {Role: "assistant", Text: "a"}}}
	}
	hold := make(chan struct{})
	var late atomic.Int32 // questions after the one that was stopped
	modelNode(t, c, "n", func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		if spec.Messages[1].Content > "q05" {
			late.Add(1)
		}
		switch spec.Messages[1].Content {
		case "q00":
			return &InferenceOutput{Text: "part", FinishReason: "length", OutputTokens: 3, TokensPerSec: 8}, nil
		case "q01":
			return nil, errors.New("the model broke")
		case "q05":
			select {
			case <-hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &InferenceOutput{Text: "ok"}, nil
	})
	start := func(body, who string, code int) string {
		var v struct{ ID string }
		json.Unmarshal([]byte(g.want(t, code, "POST", "/api/tryouts", body, who)), &v)
		return v.ID
	}
	get := func(id string) (v Tryout) {
		json.Unmarshal([]byte(g.want(t, 200, "GET", "/api/tryouts/"+id, "", "sB")), &v)
		return v
	}
	done := func(id string) (v Tryout) {
		waitFor(t, func() bool { v = get(id); return v.Done })
		return v
	}
	start(`{`, "sB", 400)
	start(`{}`, "sB", 400)
	start(`{"node":"n"}`, "sC", 400) // nothing of theirs to ask again
	v := done(start(`{"node":"n","count":-1}`, "sB", 200))
	a, b := v.Items[0].Candidate, v.Items[1].Candidate
	if len(v.Items) != 5 || v.Node != "gpu-box" || v.Model != "m" || a != (TryoutSide{Model: "m", Status: "done", Text: "part\n\n…(cut off at the length limit)", Tokens: 3, TPS: 8}) || b.Status != "failed" || !strings.Contains(b.Error, "the model broke") || v.Items[4].Candidate.Text != "ok" {
		t.Errorf("%+v", v)
	}
	// Stopping with nobody else in line for the node: the rest is not asked, though the node is free at once.
	alone := start(`{"node":"n","count":50}`, "sB", 200)
	waitFor(t, func() bool { return get(alone).Items[5].Candidate.Status == "working" })
	g.want(t, 200, "DELETE", "/api/tryouts/"+alone, "", "sB")
	waitFor(t, func() bool { return g.call("GET", "/api/tryouts/"+alone, "", "sB").Code == 404 })
	if n := late.Load(); n != 0 {
		t.Errorf("%d questions went to the node after the stop", n)
	}
	// Stopping: the rest is not asked, and it is gone once the node is free again.
	long := start(`{"node":"n","count":50}`, "sB", 200)
	if v := get(long); len(v.Items) != tryoutMaxPrompts {
		t.Errorf("%d questions", len(v.Items))
	}
	waitFor(t, func() bool { return get(long).Items[5].Candidate.Status == "working" })
	var live *Tryout
	s := c.tryouts()
	s.mu.Lock()
	live = s.m[long]
	s.m["old"] = &Tryout{ID: "old", Owner: "uB", Done: true, Created: now.Add(-tryoutKeep - time.Minute)}
	s.m["kept"] = &Tryout{ID: "kept", Owner: "uB", Done: true, Created: now.Add(-tryoutKeep + time.Minute)}
	s.m["theirs"] = &Tryout{ID: "theirs", Owner: "uC", Created: now}
	for i := range maxTryoutsEach - 2 {
		s.m[fmt.Sprint(i)] = &Tryout{Owner: "uB", Created: now.Add(-9 * tryoutKeep)}
	}
	s.mu.Unlock()
	g.want(t, 404, "GET", "/api/tryouts/old", "", "sB")
	get("kept")
	third := start(`{"node":"n","count":1}`, "sB", 200)
	start(`{"node":"n","count":1}`, "sB", 400)
	s.mu.Lock()
	if s.m["old"] != nil || s.m["kept"] == nil || s.m["0"] == nil {
		t.Error("the wrong try-outs were forgotten")
	}
	s.mu.Unlock()
	g.want(t, 404, "DELETE", "/api/tryouts/"+long, "", "sC")
	g.want(t, 200, "DELETE", "/api/tryouts/"+long, "", "sB")
	waitFor(t, func() bool { return g.call("GET", "/api/tryouts/"+long, "", "sB").Code == 404 })
	s.mu.Lock()
	if x := live.Items[5].Candidate; x.Status != "stopped" || x.Error != "stopped" || live.Items[6].Candidate.Status != "stopped" || live.Items[4].Candidate.Status != "done" {
		t.Errorf("%+v", live.Items)
	}
	s.mu.Unlock()
	close(hold)
	done(third)
	g.want(t, 200, "DELETE", "/api/tryouts/"+third, "", "sB")
	g.want(t, 404, "GET", "/api/tryouts/"+third, "", "sB")
}

func TestDraftingInstructions(t *testing.T) {
	c := chatController(t)
	p := &Project{ID: "p1", Name: "Dice", Planner: "node:n", dir: filepath.Join(c.dataDir, "projects", "p1")}
	c.projects = map[string]*Project{"p1": p}
	answer, asked := "```markdown\n- Use tabs.\n```", ""
	modelNode(t, c, "n", func(_ context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		asked = spec.Messages[len(spec.Messages)-1].Content
		if answer == "" {
			return nil, errors.New("the model broke")
		}
		return &InferenceOutput{Text: answer, FinishReason: "stop"}, nil
	})
	m := http.NewServeMux()
	m.HandleFunc("POST /{id}", c.handleDraftInstructions)
	do := func(id string) (int, string) {
		clearCooldowns(c)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, httptest.NewRequest("POST", "/"+id, nil))
		return w.Code, w.Body.String()
	}
	if code, b := do("p1"); code != 400 || !strings.Contains(b, "no files yet") {
		t.Errorf("%d %s", code, b)
	}
	writeAt(t, filepath.Join(p.repoDir(), "README.md"), "Rolls dice.\n")
	if code, b := do("p1"); code != 200 || !strings.Contains(b, `"text":"- Use tabs."`) || !strings.Contains(asked, "Rolls dice.") {
		t.Errorf("%d %s, asked %q", code, b, asked)
	}
	answer = "```\n```"
	if code, b := do("p1"); code != 400 || !strings.Contains(b, "gave no text") {
		t.Errorf("%d %s", code, b)
	}
	answer = ""
	if code, b := do("p1"); code != 400 || !strings.Contains(b, "the model broke") {
		t.Errorf("%d %s", code, b)
	}
	if code, _ := do("none"); code != 404 {
		t.Error(code)
	}
	// The files that say most come first, those that are no text or empty are left out, and it fits.
	dir := t.TempDir()
	writeAt(t, filepath.Join(dir, "README.md"), strings.Repeat("r", 5000))
	writeAt(t, filepath.Join(dir, "AGENTS.md"), "  Tabs.  \n")
	writeAt(t, filepath.Join(dir, "Makefile"), "\x00\x01")
	writeAt(t, filepath.Join(dir, "go.mod"), " \n")
	writeAt(t, filepath.Join(dir, "Dockerfile"), strings.Repeat("d", 5000))
	got := draftPrompt(dir, 5000)
	if a, r := strings.Index(got, "\n--- AGENTS.md ---\nTabs.\n"), strings.Index(got, "--- README.md ---"); a < 0 || r < a || strings.Contains(got, "--- Makefile") || strings.Contains(got, "--- go.mod") || strings.Count(got, "r") > 3100 || len(got) > 5100 || strings.Count(got, "ddd") < 100 {
		t.Errorf("%d: %.300q", len(got), got)
	}
	if got := draftPrompt(dir, 420); strings.Contains(got, "--- README") {
		t.Errorf("%q", got)
	}
}

func TestTestFilesAndOutsidePaths(t *testing.T) {
	for p, want := range map[string]bool{
		"test_a.py": true, "test_a.txt": false, "A_TEST.PY": true, "a_test.go": true, "a_spec.rb": true, "a_test.rb": true, "ATest.java": true, "ATests.java": true, "ATests.cs": true, "ATest.cs": true, "ATest.php": true, "a_test.cpp": true, "a_test.c": true,
		"x/a.test.js": true, "a.spec.tsx": true, "a.test.mjs": true, "a.spec.cjs": true, "a.test.css": false, "a.js": false, "test.js": true, "test-csv.mjs": true, "csv-test.js": true, "csv_test.cjs": true, "test/csv.mjs": true, "latest.js": false, "contest.js": false,
		`tests\a.py`: true, "x/test/a.rs": true, "__tests__/a.js": true, "spec/a.ts": true, "spec/a.rb": true, "test/A.java": true, "tests/a.go": true, "tests/data.json": false, "tests/test_x.cpp": true, "tests/x.cc": true, "test/x.c": true, "test_x.c": true, "x_test.cc": true, "test_x.h": false, "app/FooTest.kt": true, "FooTests.kt": true, "Latest.kt": false, "test/kotlin/Foo.kt": true, "testing/a.py": false, "src/main.go": false, "tests.py": false,
	} {
		if isTestFilePath(p) != want {
			t.Errorf("%s: want %v", p, want)
		}
	}
	for cmd, want := range map[string]string{
		"ls a/../../b": "a/../../b", "cat '~/x'": "~/x", `cat "/etc/passwd"`: "/etc/passwd", "OUT=/tmp/x make": "/tmp/x", "a=b make": "", "/bin/ls": "", "/usr/local/bin/x": "", "x >/dev/stdout 2>/dev/stderr </dev/stdin": "", "cat /dev/sda": "/dev/sda",
		"ls  ..": "..", "D:/x": "D:/x", "cat /ETC/x": "/ETC/x", "curl /api/v1": "", "ls a..b": "",
	} {
		if got := outsideWorkspace(cmd); got != want {
			t.Errorf("%q: %q, want %q", cmd, got, want)
		}
	}
}

func TestWhatAScriptReports(t *testing.T) {
	c, _, _ := clusterFixture(t)
	tools := []agentTool{clusterToolDefs["cluster_status"], clusterToolDefs["list_tasks"], {Name: "run_code"}}
	run := func(sr *scriptRun, outside bool, src string, dispatch func(WireToolCall, int) string) (string, []string) {
		return c.runToolScript(context.Background(), sr, scriptJSON(src), tools, nil, func() bool { return outside }, 4000, dispatch)
	}
	ok := func(WireToolCall, int) string { return "fine" }
	// A "no" of the person ends the script, and says what had run by then.
	no := func(call WireToolCall, _ int) string {
		if call.Function.Name == "list_tasks" {
			return " " + actionDeclined + "\n"
		}
		return "fine"
	}
	sr := &scriptRun{}
	text, called := run(sr, false, "print('one')\ncluster_status()\nlist_tasks()\ncluster_status()", no)
	if want := "The script stopped at its call to list_tasks. " + actionDeclined + "\nThese tool calls ran before that and are not undone: cluster_status.\n\nPrinted before it stopped:\none"; text != want || len(called) != 2 || sr.calls != 2 || sr.compute <= 0 {
		t.Errorf("%q %v %+v", text, called, sr)
	}
	if text, _ = run(sr, false, "list_tasks()", no); text != "The script stopped at its call to list_tasks. "+actionDeclined {
		t.Errorf("%q", text)
	}
	if text, _ = run(sr, true, "x = 1", ok); text != "The script ran (0 tool calls) and printed nothing. Use print() for what you need to see." {
		t.Errorf("%q", text)
	}
	if text, _ = run(sr, true, "print('mine')", ok); text != "mine" {
		t.Errorf("a script that read nothing is marked as if it had: %q", text)
	}
	if text, _ = run(sr, true, "print(cluster_status())", ok); text != scriptOutsideNote+"fine" {
		t.Errorf("%q", text)
	}
	if text, _ = run(sr, false, "print('a')\nfail('no')", ok); strings.Contains(text, "tool calls ran") || !strings.HasSuffix(text, "or call the tools one at a time.\n\nPrinted before the error:\na") {
		t.Errorf("%q", text)
	}
	if text, _ = run(sr, false, "fail('no')", ok); strings.Contains(text, "Printed") {
		t.Errorf("%q", text)
	}
	if text, called = run(sr, false, "call('run_code', code='1')", ok); len(called) != 0 || !strings.Contains(text, "Error") {
		t.Errorf("%q %v", text, called)
	}
	if text, _ = c.runToolScript(context.Background(), &scriptRun{}, `{"script":5}`, tools, nil, nil, 4000, ok); !strings.Contains(text, `give the script as text`) {
		t.Errorf("%q", text)
	}
	if text, _ = run(&scriptRun{calls: scriptCallsPerReply}, false, "print(1)", ok); !strings.Contains(text, fmt.Sprintf("made %d tool calls", scriptCallsPerReply)) {
		t.Errorf("%q", text)
	}
	if text, called = run(&scriptRun{calls: scriptCallsPerReply - 1}, false, "cluster_status()\ncluster_status()", ok); len(called) != 1 {
		t.Errorf("%q %v", text, called)
	}
	if text, _ = run(&scriptRun{}, false, "for i in range(20000):\n    print('0123456789')", ok); !strings.Contains(text, "print less") {
		t.Errorf("%.200q", text[max(0, len(text)-200):])
	}
	// Tools with one parameter, or with required ones, can be called without its name.
	props := func(names ...string) map[string]any {
		m := map[string]any{}
		for _, n := range names {
			m[n] = 1
		}
		return m
	}
	for _, x := range []struct {
		p    map[string]any
		want []string
	}{{map[string]any{"required": []string{"b", "a"}, "properties": props("a", "b")}, []string{"b", "a"}}, {map[string]any{"required": []any{"a", 5}, "properties": props("a", "b")}, []string{"a"}}, {map[string]any{"properties": props("only")}, []string{"only"}},
		{map[string]any{"properties": props("a", "b")}, nil}, {nil, nil}, {map[string]any{"required": []string{"a"}, "properties": props("a")}, []string{"a"}}} {
		if got := positional(x.p); !slices.Equal(got, x.want) {
			t.Errorf("%v: %v", x.p, got)
		}
	}
	for name, want := range map[string]bool{"cluster_status": true, projectReadTools[0].Name: true, "web_search": true, "something": false} {
		if scriptReserves(name) != want {
			t.Errorf("%s: want %v", name, want)
		}
	}
	var none *clusterTools
	if none.scriptAlias("x") != "" || (&clusterTools{}).scriptAlias("x") != "" || (&clusterTools{conn: &connectorTools{}}).scriptAlias("x") != "" {
		t.Error("a name for nothing")
	}
	pr := chatToolset{project: &projectReads{}}
	if scriptOffered(pr, tools[:1], scriptMinCtx) || !scriptOffered(pr, tools[:2], scriptMinCtx) || scriptOffered(pr, tools[:2], scriptMinCtx-1) || scriptOffered(pr, tools[1:], scriptMinCtx) {
		t.Error("scripts need two tools to call and room")
	}
}

// A stopped try-out asks nothing more, also when the node is free at that moment.
func TestAStoppedTryoutAsksNothingMore(t *testing.T) {
	c := chatController(t)
	var asked atomic.Int32
	modelNode(t, c, "n", func(context.Context, InferenceSpec) (*InferenceOutput, error) {
		asked.Add(1)
		return &InferenceOutput{Text: "ok"}, nil
	})
	ctx, stop := context.WithCancel(context.Background())
	stop()
	v := &Tryout{Items: make([]TryoutItem, 40)}
	for i := range v.Items {
		c.tryoutOne(ctx, v, i, "n")
		if s := v.Items[i].Candidate; s.Status != "stopped" || s.Error != "stopped" {
			t.Fatalf("question %d after the stop: %+v", i, s)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("%d questions reached the node after the stop", n)
	}
}
