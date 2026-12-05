package main

// Offline eval for the local-model prompt work (docs/roadmap/local-model-prompt-tuning.md). Each table is
// a set of answers a local model really writes (or is likely to), with what must come out. The tests
// print a score line per set (go test -run PromptEval -v) and fail on any miss, so a change to a parser
// or prompt that loses a case shows up here, with no model needed. The same ideas run against real
// models in testing/prompt_eval.py.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

type callCase struct {
	name  string
	text  string
	tools []agentTool
	want  []string // "tool:key=value" per expected call, in order
	rest  string   // text left after the calls ("" = anything is fine when want is empty)
}

func callSig(c toolCall) string {
	var a map[string]any
	json.Unmarshal([]byte(c.Args), &a)
	var keys []string
	for k, v := range a {
		keys = append(keys, fmt.Sprintf("%s=%v", k, v))
	}
	if len(keys) == 0 {
		return c.Name
	}
	return c.Name + ":" + strings.Join(sortedStrings(keys), ",")
}

func sortedStrings(s []string) []string {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s
}

func clusterToolList() []agentTool {
	ct := &clusterTools{plain: true, admin: true}
	return ct.tools()
}

func TestPromptEvalTextToolCalls(t *testing.T) {
	cl := clusterToolList()
	proj := append(append([]agentTool(nil), projectReadTools...), threadReadTool)
	cases := []callCase{
		{"bracket", "[read_file] [path:README.md] [/read_file]", proj, []string{"read_file:path=README.md"}, ""},
		{"tag json", `<tool_call>{"name":"search","arguments":{"pattern":"foo"}}</tool_call>`, proj, []string{"search:pattern=foo"}, ""},
		{"tag json parameters key", `<tool_call>{"name":"search","parameters":{"pattern":"foo"}}</tool_call>`, proj, []string{"search:pattern=foo"}, ""},
		{"tag json string args", `<tool_call>{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}</tool_call>`, proj, []string{"read_file:path=a.go"}, ""},
		{"tag unclosed", `<tool_call>{"name":"cluster_status","arguments":{}}`, cl, []string{"cluster_status"}, ""},
		{"qwen xml", "<tool_call>\n<function=task_status>\n<parameter=task_id>\nt_ab12\n</parameter>\n</function>\n</tool_call>", cl, []string{"task_status:task_id=t_ab12"}, ""},
		{"qwen xml no wrapper", "<function=load_model><parameter=model>qwen3-coder-30b</parameter><parameter=node>node02</parameter></function>", cl, []string{"load_model:model=qwen3-coder-30b,node=node02"}, ""},
		{"qwen xml unknown tool", "<function=rm_rf><parameter=path>/</parameter></function>", cl, nil, ""},
		{"whole json", `{"name": "cluster_status", "arguments": {}}`, cl, []string{"cluster_status"}, ""},
		{"whole json fenced", "```json\n{\"name\": \"list_tasks\", \"arguments\": {\"limit\": 5}}\n```", cl, []string{"list_tasks:limit=5"}, ""},
		{"whole json parameters", `{"name": "task_status", "parameters": {"task_id": "t_1"}}`, cl, []string{"task_status:task_id=t_1"}, ""},
		{"python call", "cluster_status()", cl, []string{"cluster_status"}, ""},
		{"python call kwargs", `task_files(task_id="t_9", path="main.py")`, cl, []string{"task_files:path=main.py,task_id=t_9"}, ""},
		{"python call positional", `task_status("t_7")`, cl, []string{"task_status:task_id=t_7"}, ""},
		{"python in brackets", "[list_models()]", cl, []string{"list_models"}, ""},
		{"call plus words", "Let me check.\n[cluster_status] [/cluster_status]\n", cl, []string{"cluster_status"}, "Let me check."},
		{"prose with a tool name", "You can run cluster_status to see the nodes.", cl, nil, ""},
		{"prose with parens", "Call cluster_status() whenever you like, it is cheap.", cl, nil, ""},
		{"fenced example is not a call", "Example:\n```\ncluster_status()\n```", cl, nil, ""},
		{"quoted line is not a call", "> cluster_status()", cl, nil, ""},
		{"not offered", `{"name": "load_model", "arguments": {"model": "x", "node": "y"}}`, projectReadTools, nil, ""},
		{"plain brackets", "see [1] and [note] here", proj, nil, ""},
		{"json that is not a call", `{"title": "plan", "subtasks": []}`, cl, nil, ""},
	}
	pass := 0
	for _, c := range cases {
		calls, rest := textToolCalls(c.text, c.tools)
		var got []string
		for _, call := range calls {
			got = append(got, callSig(call))
		}
		ok := strings.Join(got, "|") == strings.Join(c.want, "|")
		if ok && len(c.want) > 0 && c.rest != "" && rest != c.rest {
			ok = false
		}
		if ok {
			pass++
		} else {
			t.Errorf("%s: got %v rest %q, want %v", c.name, got, rest, c.want)
		}
	}
	t.Logf("textToolCalls: %d/%d", pass, len(cases))
}

func TestPromptEvalActionBlocks(t *testing.T) {
	cases := []struct {
		name, text string
		tasks      []string
		threads    int
		sends      int
	}{
		{"exact", "On it.\n[start task]\nAdd a test\n[/start task]", []string{"Add a test"}, 0, 0},
		{"underscore", "[start_task]\nAdd a test\n[/start_task]", []string{"Add a test"}, 0, 0},
		{"capitals", "[Start Task]\nAdd a test\n[/Start Task]", []string{"Add a test"}, 0, 0},
		{"angle", "<start_task>\nAdd a test\n</start_task>", []string{"Add a test"}, 0, 0},
		{"unclosed at end", "Starting it.\n[start task]\nAdd a test for the parser", []string{"Add a test for the parser"}, 0, 0},
		{"mentioned in prose", "I write [start task] blocks when you ask for work.", nil, 0, 0},
		{"thread", "[start thread]\nTitle: Review\nBrief: look at the README\n[/start thread]", nil, 1, 0},
		{"thread unclosed", "[start_thread]\nTitle: Review\nBrief: look at the README", nil, 1, 0},
		{"to thread", "[to_thread]\nThread: Review\nMessage: also check docs\n[/to_thread]", nil, 0, 1},
		{"to thread needs close", "[to thread]\nThread: Review\nMessage: also check docs", nil, 0, 0},
		{"prose line starting with the tag", "[start task] blocks are how I start work.", nil, 0, 0},
		{"two tasks", "[start task]\nOne\n[/start task]\n[start task]\nTwo\n[/start task]", []string{"One", "Two"}, 0, 0},
	}
	pass := 0
	for _, c := range cases {
		rest, tasks := splitTaskBlocks(c.text)
		rest, threads := splitThreadBlocks(rest)
		rest, sends := splitToThreadBlocks(rest)
		_ = rest
		if strings.Join(tasks, "|") == strings.Join(c.tasks, "|") && len(threads) == c.threads && len(sends) == c.sends {
			pass++
		} else {
			t.Errorf("%s: tasks %v threads %d sends %d", c.name, tasks, len(threads), len(sends))
		}
	}
	t.Logf("action blocks: %d/%d", pass, len(cases))
}

func TestPromptEvalPlanSchema(t *testing.T) {
	branches := func(raw json.RawMessage) int {
		var v struct {
			AnyOf []json.RawMessage `json:"anyOf"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		if len(v.AnyOf) == 0 {
			return 1
		}
		return len(v.AnyOf)
	}
	for _, c := range []struct {
		ask, files bool
		want       int
	}{{false, false, 1}, {true, false, 2}, {false, true, 2}, {true, true, 3}} {
		raw := planSchemaFor(c.ask, c.files)
		if !json.Valid(raw) || branches(raw) != c.want {
			t.Errorf("ask=%v files=%v: %d branches, want %d", c.ask, c.files, branches(raw), c.want)
		}
	}
	if !strings.Contains(string(planSchemaFor(false, false)), `"kind"`) {
		t.Error("an investigate subtask cannot be written under the schema")
	}
	plan := string(planSchemaFor(false, false))
	for _, want := range []string{`"maxItems":12`, `"enum":["easy","normal","hard"]`, `"maxItems":6`} {
		if !strings.Contains(plan, want) {
			t.Errorf("plan-only schema lacks %s", want)
		}
	}
	if strings.Contains(plan, "questions") || strings.Contains(plan, "need_files") {
		t.Error("the plan-only schema still allows questions or need_files")
	}
	if !strings.Contains(string(planSchemaFor(true, false)), `"maxItems":2`) {
		t.Error("questions are not capped at 2")
	}
}

func TestPromptEvalPlannerAnswers(t *testing.T) {
	good := `{"title":"T","summary":"S","subtasks":[{"id":"t1","title":"a","files":["a.py"],"instructions":"x"},{"id":"t2","title":"b","files":["b.py"],"depends_on":["t1"],"instructions":"y"}]}`
	dup := `{"title":"T","summary":"S","subtasks":[{"id":"t1","title":"a","files":["a.py"],"instructions":"x"},{"id":"t2","title":"b","files":["a.py"],"instructions":"y"}]}`
	nofiles := `{"title":"T","summary":"S","subtasks":[{"id":"t1","title":"a","files":[],"instructions":"x"}]}`
	cases := []struct {
		name, text string
		ok         bool
	}{
		{"plain", good, true},
		{"fenced", "```json\n" + good + "\n```", true},
		{"preamble", "Here is the plan:\n" + good, true},
		{"shared file is merged into one subtask", dup, true},
		{"no files", nofiles, false},
		{"not json", "I would split this into two parts.", false},
	}
	pass := 0
	for _, c := range cases {
		p := &Plan{}
		err := json.Unmarshal([]byte(extractJSON(c.text)), p)
		if err == nil {
			mergeSharedFiles(p)
			err = validatePlan(p)
		}
		if (err == nil) == c.ok {
			pass++
		} else {
			t.Errorf("%s: err %v, want ok=%v", c.name, err, c.ok)
		}
	}
	t.Logf("planner answers: %d/%d", pass, len(cases))
}

func TestPromptEvalFailureFocus(t *testing.T) {
	pad := func(n int) string { return strings.Repeat("some log line\n", n) }
	cases := []struct {
		name, out string
		want      []string // substrings the focus must hold
		none      bool
	}{
		{"short", "FAIL: test_a\n", nil, true},
		{"unknown runner", pad(80), nil, true},
		{"go test", pad(70) + "--- FAIL: TestA (0.00s)\n    a_test.go:9: got 1 want 2\n--- FAIL: TestB (0.00s)\n    b_test.go:3: boom\nFAIL\nFAIL\tx\t0.01s\n",
			[]string{"TestA", "got 1 want 2", "FAIL\tx"}, false},
		{"unittest", pad(70) + "======\nFAIL: test_one (t.T)\n----\nAssertionError: 1 != 2\n\n======\nFAIL: test_two (t.T)\n----\nAssertionError: 3 != 4\n\nRan 2 tests in 0.1s\n\nFAILED (failures=2)\n",
			[]string{"test_one", "1 != 2", "FAILED (failures=2)"}, false},
		{"pytest", pad(70) + "_______ test_a _______\n\n    assert 1 == 2\nE   assert 1 == 2\n_______ test_b _______\n    assert 3 == 4\n=== 2 failed in 0.1s ===\n",
			[]string{"test_a", "assert 1 == 2", "2 failed"}, false},
		{"go nested subtest", pad(70) + "--- FAIL: TestA (0.00s)\n    --- FAIL: TestA/sub (0.00s)\n        a_test.go:9: nested\n--- FAIL: TestB (0.00s)\nFAIL\nFAIL\tx\t0.01s\n",
			[]string{"TestA/sub", "nested"}, false},
		{"jest", pad(70) + "  ● adds numbers\n\n    expect(received).toBe(expected)\n\n  ● subtracts\n    nope\nTests:       2 failed, 3 passed, 5 total\n",
			[]string{"adds numbers", "toBe", "2 failed"}, false},
		{"cargo", pad(70) + "---- tests::a stdout ----\nthread panicked at 'left == right'\n---- tests::b stdout ----\nother\ntest result: FAILED. 1 passed; 2 failed\n",
			[]string{"tests::a", "left == right", "test result: FAILED"}, false},
	}
	pass := 0
	for _, c := range cases {
		f := failureFocus(c.out)
		ok := true
		if c.none {
			ok = f == ""
		} else {
			for _, w := range c.want {
				ok = ok && strings.Contains(f, w)
			}
			// the second failure of the same run must not be the focus
			ok = ok && !strings.Contains(f, "TestB") && !strings.Contains(f, "test_two") && !strings.Contains(f, "test_b") && !strings.Contains(f, "subtracts") && !strings.Contains(f, "tests::b")
			ok = ok && len(strings.Split(f, "\n")) <= focusMaxLines+3
		}
		if ok {
			pass++
		} else {
			t.Errorf("%s: focus %q", c.name, f)
		}
	}
	t.Logf("failure focus: %d/%d", pass, len(cases))
}

func TestPromptEvalWorkerSkeleton(t *testing.T) {
	s := answerSkeleton([]string{"src/store.py", "tests/test_store.py"})
	i, j := strings.Index(s, "<<<FILE src/store.py>>>"), strings.Index(s, "<<<FILE tests/test_store.py>>>")
	if i < 0 || j < i || strings.Count(s, "<<<END>>>") != 2 {
		t.Fatalf("skeleton: %q", s)
	}
	// the skeleton must itself parse as the format the parser reads (an empty-looking file stays empty)
	if got := parseFileBlocks(strings.ReplaceAll(s, "(complete file)", "x=1")); len(got) != 2 {
		t.Fatalf("skeleton blocks do not parse: %+v", got)
	}
}

func TestPromptEvalToolDescriptions(t *testing.T) {
	var all []agentTool
	all = append(all, clusterToolList()...)
	all = append(all, chatWebTools...)
	all = append(all, projectReadTools...)
	all = append(all, threadReadTool)
	for _, tl := range all {
		d := tl.Description
		if !strings.Contains(d, "Use when:") {
			t.Errorf("%s: no \"Use when:\" in its description", tl.Name)
		}
		if n := len(strings.Fields(d)); n > 60 {
			t.Errorf("%s: description is %d words (limit 60)", tl.Name, n)
		}
	}
}
