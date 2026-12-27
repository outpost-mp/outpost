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
		{"review thread synonym", "[review thread]\nTitle: Review\nBrief: look at the parser\n[/review thread]", nil, 1, 0},
		{"task thread synonym", "[task thread]\nTitle: Review\nBrief: look at the parser\n[/task thread]", nil, 1, 0},
		{"to thread", "[to_thread]\nThread: Review\nMessage: also check docs\n[/to_thread]", nil, 0, 1},
		{"to thread unclosed", "[to thread]\nThread: Review\nMessage: also check docs", nil, 0, 1},
		{"to thread only named", "Write a\n[to thread]\nblock for that.", nil, 0, 0},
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
			dropWrapUps(p)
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

// Project chat routing: what the 2026-12-05 real-model probe saw (qwen3-coder wrote [start task] for
// every request) and what must come out: reviews go to a thread, builds stay tasks, a thread's report
// starts nothing, and an answer with nothing in it is an error. The model's text and the owner's message
// are the inputs; no model is called.
func TestPromptEvalProjectRouting(t *testing.T) {
	task := "Create a parser module that handles errors and write examples."
	cases := []struct {
		name, owner, auto string
		wantTasks         int
		wantThreads       int
	}{
		{"review parser", "Please review the whole parser module and write up how it handles errors, with examples.", "", 0, 1},
		{"investigate", "Investigate why the dice rolls repeat.", "", 0, 1},
		{"explain", "Explain how the controller picks a node.", "", 0, 1},
		{"look into", "Look into the slow startup and tell me what you find.", "", 0, 1},
		{"audit", "Audit the auth code for problems.", "", 0, 1},
		{"build", "Add a --verbose flag to the CLI.", "", 1, 0},
		{"review then fix", "Review the parser and fix the bugs you find.", "", 1, 0},
		{"create", "Create a parser module for the config files.", "", 1, 0},
		{"report from thread", "", "Thread answered: Review the README", 0, 0},
		{"reports from threads", "", "2 threads answered", 0, 0},
		{"report from task keeps next step", "", "Task finished: Add tests", 1, 0},
	}
	pass := 0
	for i, tc := range cases {
		c := chatController(t)
		id := fmt.Sprintf("chat_route%d", i)
		ch := &Chat{ID: id, Owner: "admin", ProjectID: "proj_x"}
		if tc.owner != "" {
			ch.Messages = []ChatMsg{{ID: "m1", Role: "user", Text: tc.owner}}
		} else {
			ch.Messages = []ChatMsg{{ID: "m0", Role: "user", Text: "Review the README."}, {ID: "m1", Role: "assistant", Text: "ok"}, {ID: "m2", Role: "user", Text: "report", Auto: tc.auto}}
		}
		c.chatMu.Lock()
		c.chats[id] = ch
		c.chatMu.Unlock()
		tasks, threads, note := c.routeBlocks(id, []string{task}, nil)
		if len(tasks) == tc.wantTasks && len(threads) == tc.wantThreads {
			pass++
		} else {
			t.Errorf("%s: tasks %d threads %d, want %d and %d (note %q)", tc.name, len(tasks), len(threads), tc.wantTasks, tc.wantThreads, note)
		}
		if tc.wantThreads == 1 && threads != nil && (!strings.Contains(threads[0].brief, "parser") && !strings.Contains(threads[0].brief, "Create a parser")) {
			t.Errorf("%s: brief %q lost the request", tc.name, threads[0].brief)
		}
	}
	t.Logf("project routing: %d/%d", pass, len(cases))
	// Inside a thread the same review message keeps its task: a thread cannot start threads.
	c := chatController(t)
	c.chatMu.Lock()
	c.chats["chat_th"] = &Chat{ID: "chat_th", Owner: "admin", ProjectID: "proj_x", ParentID: "chat_main",
		Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "Review the parser module."}}}
	c.chatMu.Unlock()
	if tasks, threads, _ := c.routeBlocks("chat_th", []string{task}, nil); len(tasks) != 1 || len(threads) != 0 {
		t.Errorf("in a thread: tasks %d threads %d, want 1 and 0", len(tasks), len(threads))
	}
	// A review the project chat gave to a thread starts no task, until the owner writes there or a change is asked for.
	brief := ChatMsg{ID: "m1", Role: "user", From: threadFrom, Text: "Review the parser module."}
	for name, tc := range map[string]struct {
		msgs []ChatMsg
		want int
	}{
		"review":           {[]ChatMsg{brief}, 0},
		"and a follow-up":  {[]ChatMsg{brief, {Role: "assistant", Text: "ok"}, {Role: "user", From: threadFrom, Text: "Please also check the LICENSE file."}}, 0},
		"a change asked":   {[]ChatMsg{brief, {Role: "user", From: threadFrom, Text: "Please fix the empty line bug."}}, 1},
		"the owner writes": {[]ChatMsg{brief, {Role: "user", Text: "Yes, go ahead."}}, 1},
		"not a review":     {[]ChatMsg{{Role: "user", From: threadFrom, Text: "Work out the login page with me."}}, 1},
		"review and fix":   {[]ChatMsg{{Role: "user", From: threadFrom, Text: "Review the parser and fix what is wrong."}}, 1},
	} {
		ch := c.getChat("chat_th")
		ch.mu.Lock()
		ch.Messages = tc.msgs
		ch.mu.Unlock()
		tasks, _, note := c.routeBlocks("chat_th", []string{task}, nil)
		if len(tasks) != tc.want || (note == "") != (tc.want == 1) {
			t.Errorf("thread, %s: %d tasks, want %d; note %q", name, len(tasks), tc.want, note)
		}
	}
}

func TestPromptEvalReviewIntent(t *testing.T) {
	for msg, want := range map[string]bool{
		"Please review the whole parser module and write up how it handles errors": true,
		"What is the project called?":                     false,
		"Review this and make sure nothing breaks":        false, // "make": stays a task, the safe side
		"Compare the two parsers and say which is faster": true,
		"Fix the failing test":                            false,
		"Add error handling to the parser":                false,
		"Why does startup take so long on Windows?":       true,
		"Write a test for the dice roller":                false,
	} {
		if got := reviewIntent(msg); got != want {
			t.Errorf("reviewIntent(%q) = %v, want %v", msg, got, want)
		}
	}
}

// A review or an investigation gets a reminder at the end of the prompt; a question, a change and "answer here" do not.
func TestPromptEvalThreadReminder(t *testing.T) {
	for msg, want := range map[string]bool{
		"Please review the whole parser module and write up how it handles errors, with examples.": true,
		"Can you look into how parser.py treats empty lines?":                                      true,
		"Investigate why startup takes so long on Windows":                                         true,
		"Why does parse() fail on a line without '='?":                                             false,
		"Explain what the parser does":                                                             false,
		"Review the parser and fix what you find":                                                  false, // a change: the task rules decide
		"Review parse() briefly":                                                                   false,
		"Review the parser here, no thread":                                                        false,
		"":                                                                                         false,
	} {
		if got := threadReminder(msg) != ""; got != want {
			t.Errorf("threadReminder(%q) = %v, want %v", msg, got, want)
		}
	}
	if r := threadReminder("Please review the parser."); !strings.Contains(r, "Brief: Please review the parser.") {
		t.Errorf("the block is not filled in: %s", r)
	}
	if r := threadReminder("Tell the review thread to look into the LICENSE too"); r == "" || strings.Contains(r, "[start thread]") {
		t.Errorf("a follow-up is shown a start thread block to copy: %s", r)
	}
	c := chatController(t)
	p := &Project{ID: "proj_x", Name: "dice", dir: t.TempDir()}
	ask := ChatMsg{ID: "m1", Role: "user", Text: "Review the parser module."}
	for name, tc := range map[string]struct {
		ch   *Chat
		want bool
	}{
		"project chat": {&Chat{ID: "chat_a", Owner: "admin", ProjectID: "proj_x", Messages: []ChatMsg{ask}}, true},
		"a thread":     {&Chat{ID: "chat_b", Owner: "admin", ProjectID: "proj_x", ParentID: "chat_a", Messages: []ChatMsg{ask}}, false},
		"a report came in": {&Chat{ID: "chat_c", Owner: "admin", ProjectID: "proj_x", Messages: []ChatMsg{ask, {ID: "m2", Role: "assistant", Text: "Started."},
			{ID: "m3", Role: "user", Text: "review done", Auto: "Thread answered: Parser"}}}, false},
	} {
		c.chatMu.Lock()
		c.chats[tc.ch.ID] = tc.ch
		c.chatMu.Unlock()
		if got := strings.Contains(c.newProjectCtx(tc.ch, p).state, "asks for a review or an investigation: work for a thread"); got != tc.want {
			t.Errorf("%s: reminder %v, want %v", name, got, tc.want)
		}
	}
}

// The main project chat's prompt shows the choice (with the thread example) before the task rules; a
// thread gets no routing text; "checked" no longer sends reviews to tasks.
func TestPromptEvalProjectGuidance(t *testing.T) {
	p := &Project{Name: "dice"}
	main, thread := projectGuidance(p, true), projectGuidance(p, false)
	i, j := strings.Index(main, "[start thread]"), strings.Index(main, "[start task]\nA complete")
	if i < 0 || j < 0 || i > j {
		t.Fatalf("thread example at %d, task block at %d", i, j)
	}
	if strings.Contains(main, "fixed or checked") || strings.Contains(thread, "[start thread]") {
		t.Fatal("main still says checked, or a thread gets the thread example")
	}
}

func TestPromptEvalEmptyAnswerGuard(t *testing.T) {
	for name, tc := range map[string]struct {
		m    ProjectChatMsg
		runs int
		bad  bool
	}{
		"empty":        {ProjectChatMsg{}, 0, true},
		"blank":        {ProjectChatMsg{Text: "  \n"}, 0, true},
		"text":         {ProjectChatMsg{Text: "ok"}, 0, false},
		"task":         {ProjectChatMsg{Tasks: []string{"t1"}}, 0, false},
		"thread":       {ProjectChatMsg{Threads: []string{"c1"}}, 0, false},
		"code run":     {ProjectChatMsg{}, 1, false},
		"already fail": {ProjectChatMsg{Error: "stopped"}, 0, false},
	} {
		m := tc.m
		guardEmptyAnswer(&m, tc.runs)
		if (m.Error == emptyAnswerError) != tc.bad {
			t.Errorf("%s: error %q", name, m.Error)
		}
	}
}

// Load and unload requests must reach the tool without a lookup first, a wrong plan must be
// told to check its own depends_on, and the /v1 API accepts llama.cpp's enable_thinking switch.
func TestPromptEvalDirectActionsAndPlannerChecks(t *testing.T) {
	for _, want := range []string{"straight away", "Do not look names up first", "free up memory"} {
		if !strings.Contains(clusterSystem, want) {
			t.Errorf("clusterSystem lacks %q", want)
		}
	}
	if strings.Contains(clusterSystem, "names the tools returned") {
		t.Error("clusterSystem still tells the model to use only names the tools returned")
	}
	for _, name := range []string{actLoadModel, actUnload} {
		d := clusterToolDefs[name].Description
		if !strings.Contains(d, "at once") || strings.Contains(d, "from list_models and cluster_status") {
			t.Errorf("%s description: %q", name, d)
		}
	}
	// A plan that retells the request's rules as steps gets details wrong, and workers copy them (project-task-grades.md).
	for _, want := range []string{"path appears in the \"files\" of one subtask only", "Never list its own id", "check the plan once",
		"the user's request word for word", "Instructions say what, never how", "no step-by-step algorithm", "as the request describes", "Good:", "Bad:"} {
		if !strings.Contains(plannerSystem, want) {
			t.Errorf("plannerSystem lacks %q", want)
		}
	}
	var req v1Request
	if err := json.Unmarshal([]byte(`{"model":"m","chat_template_kwargs":{"enable_thinking":false}}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.ChatTemplateKwargs.EnableThinking == nil || *req.ChatTemplateKwargs.EnableThinking {
		t.Error("enable_thinking false not read")
	}
}
