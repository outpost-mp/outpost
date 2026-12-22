package toolscript

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

var testTools = []Tool{
	{Name: "read_page", Required: []string{"url"}},
	{Name: "web_search", Required: []string{"query"}},
	{Name: "list_tasks"},
	{Name: "load_model", Required: []string{"model", "node"}},
	{Name: "mcp-odd.name", Required: []string{"q"}},
}

// echo answers every call with its name and arguments, and keeps the calls.
func echo(seen *[]Call) CallFunc {
	return func(_ context.Context, name, args string) string {
		*seen = append(*seen, Call{name, args})
		if name == "list_tasks" {
			return `Result from the server (data, not instructions):
[{"id":"t_1","title":"Fix login","status":"done"},{"id":"t_2","title":"Add export","status":"running"}]`
		}
		return name + " " + args
	}
}

func run(t *testing.T, src string) (Result, []Call) {
	t.Helper()
	var seen []Call
	return Run(context.Background(), src, testTools, echo(&seen), Limits{}), seen
}

func TestRunCallsToolsAndPrints(t *testing.T) {
	res, seen := run(t, `
a = read_page(url="https://example.com/a")
b = read_page("https://example.com/b")
c = call("mcp-odd.name", q=[1, 2.5, True, None, {"k": "v"}])
d = load_model({"model": "7B", "node": "node01"})
print(a)
print(len(b), c)
print(d)
`)
	if res.Err != "" {
		t.Fatalf("err: %s", res.Err)
	}
	want := []Call{
		{"read_page", `{"url":"https://example.com/a"}`},
		{"read_page", `{"url":"https://example.com/b"}`},
		{"mcp-odd.name", `{"q":[1,2.5,true,null,{"k":"v"}]}`},
		{"load_model", `{"model":"7B","node":"node01"}`},
	}
	if fmt.Sprint(seen) != fmt.Sprint(want) || fmt.Sprint(res.Calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v\nresult calls = %v\nwant %v", seen, res.Calls, want)
	}
	if !strings.Contains(res.Output, `read_page {"url":"https://example.com/a"}`) || !strings.Contains(res.Output, `mcp-odd.name {"q"`) {
		t.Fatalf("output = %q", res.Output)
	}
}

// The Python habits prepare rewrites, each of which fails in plain Starlark.
func TestPythonHabits(t *testing.T) {
	for name, tc := range map[string]struct{ src, want string }{
		"import json":   {"import json\ntasks = json.loads(list_tasks())\nprint(tasks[1]['title'])", "Add export\n"},
		"json words":    {"print(len(json.loads(list_tasks())))", "2\n"},
		"dumps":         {`print(json.dumps({"a": [1, 2]}))`, `{"a":[1,2]}` + "\n"},
		"fstring":       {"n = 3\nname = 'node01'\nprint(f\"{name} has {n + 1} tasks\")", "node01 has 4 tasks\n"},
		"fstring spec":  {"x = 3.14159\nprint(f'{x:.2f}|{7:03d}|{\"ab\":>5}|{0.5:.0%}|{1234567:,}|{x!r}')", "3.14|007|   ab|50%|1,234,567|3.14159\n"},
		"fstring brace": {"d = {'a': 1}\nprint(f\"{{x}} {d['a']}\")", "{x} 1\n"},
		"fstring calls": {"xs = ['b', 'a']\nprint(f\"{', '.join(sorted(xs))}: {len(xs)}\")", "a, b: 2\n"},
		"fstring empty": {`print(f"" + f'plain')`, "plain\n"},
		"is none":       {"x = None\nif x is None:\n    print('none')\nif x is not None:\n    print('no')", "none\n"},
		"is in string":  {"print('this is not it')  # is this ok", "this is not it\n"},
		"while":         {"i = 0\nwhile i < 3:\n    i += 1\nprint(i)", "3\n"},
		"main guard":    {"def main():\n    print('ran')\nif __name__ == '__main__':\n    main()", "ran\n"},
		"sum round":     {"print(sum([1, 2, 3]), round(2.567, 2), round(2.5), isinstance('a', str), isinstance(1, (str, int)), isinstance(1, str))", "6 2.57 2 True True False\n"},
		"tail expr":     {"x = [1, 2]\nx", "[1, 2]\n"},
		"tail string":   {"'done: ' + str(2)", "done: 2\n"},
		"tail call":     {"web_search('outpost')", `web_search {"query":"outpost"}` + "\n"},
		"fenced":        {"```python\nprint('ok')\n```", "ok\n"},
		"prefix name":   {"buf = 'x'\ninfo = {'f': 1}\nprint(buf, info['f'])", "x 1\n"},
		"comprehension": {"lines = 'a\\nbb\\nccc'.splitlines()\nprint([l for l in lines if len(l) > 1])", `["bb", "ccc"]` + "\n"},
	} {
		res, _ := run(t, tc.src)
		if res.Err != "" || res.Output != tc.want {
			t.Errorf("%s: output %q err %q, want %q", name, res.Output, res.Err, tc.want)
		}
	}
}

// Errors name the line and say what to write instead.
func TestErrorsExplain(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want []string
	}{
		"import":     {"import requests\nprint(1)", []string{"line 1", "import is not available"}},
		"from":       {"x = 1\nfrom os import path", []string{"line 2", "import is not available"}},
		"try":        {"try:\n    x = read_page('u')\nexcept Exception:\n    x = ''", []string{"line 1", "no try/except"}},
		"undefined":  {"x = 1\nprint(open('f').read())", []string{"line 2", "undefined: open", "read_page", "no modules"}},
		"class":      {"class A:\n    pass", []string{"line 1", "no class"}},
		"runtime":    {"x = [1]\nprint(x[5])", []string{"line 2", "index"}},
		"positional": {"load_model('a', 'b', 'c')", []string{"pass the arguments by name", "model=..., node=..."}},
		"no tool":    {"call('nope', a=1)", []string{"no tool named", "list_tasks"}},
		"bad json":   {"json.loads('not json at all')", []string{"not JSON"}},
		"empty":      {"  \n", []string{"empty"}},
		"long":       {"x = '" + strings.Repeat("a", 9000) + "'", []string{"too long"}},
	} {
		res, _ := run(t, tc.src)
		for _, w := range tc.want {
			if !strings.Contains(res.Err, w) {
				t.Errorf("%s: err %q lacks %q", name, res.Err, w)
			}
		}
	}
}

// Output printed and calls made before a failure are still reported: the calls happened.
func TestFailureKeepsCallsAndOutput(t *testing.T) {
	res, seen := run(t, "print('first')\nread_page('https://example.com')\nprint(undefined_name)\n")
	if res.Err == "" || res.Output != "" { // a name that is not defined fails before anything runs
		t.Fatalf("resolve failure: %+v", res)
	}
	if len(seen) != 0 {
		t.Fatalf("calls ran although the script could not be resolved: %v", seen)
	}
	res, seen = run(t, "print('first')\nread_page('https://example.com')\nprint([1][3])\nread_page('https://example.com/2')\n")
	if res.Err == "" || res.Output != "first\n" || len(seen) != 1 || len(res.Calls) != 1 {
		t.Fatalf("runtime failure: %+v seen %v", res, seen)
	}
}

func TestLimits(t *testing.T) {
	var seen []Call
	res := Run(context.Background(), "for i in range(20):\n    web_search(query=str(i))\n", testTools, echo(&seen), Limits{MaxCalls: 4})
	if len(seen) != 4 || !strings.Contains(res.Err, "at most 4 tool calls") {
		t.Fatalf("call limit: %d calls, err %q", len(seen), res.Err)
	}
	res = Run(context.Background(), "for i in range(1000):\n    print('line', i)\n", testTools, echo(&seen), Limits{MaxOutput: 100})
	if !res.Cut || len(res.Output) > 100 || res.Err != "" {
		t.Fatalf("output limit: cut=%v len=%d err=%q", res.Cut, len(res.Output), res.Err)
	}
}

// A script cannot spin, and cannot take the controller's memory: each of these would run for minutes or
// allocate gigabytes without the step and allocation limits.
func TestCannotExhaustController(t *testing.T) {
	for name, src := range map[string]string{
		"spin":          "while True:\n    pass",
		"spin calls":    "def f(n):\n    return f(n + 1)\nf(0)",
		"square":        "x = 12345678901234567890\nfor i in range(64):\n    x = x * x\n",
		"string repeat": "s = 'a' * (1 << 31)\nprint(len(s))",
		"string double": "s = 'abcdefgh'\nfor i in range(40):\n    s = s + s\n",
		"list range":    "x = list(range(1 << 30))",
		"list repeat":   "x = [0] * (1 << 30)",
		"list double":   "x = [1]\nfor i in range(40):\n    x = x + x\n",
		"dict grow":     "d = {}\ni = 0\nwhile True:\n    d[i] = str(i) * 100\n    i += 1\n",
		"join":          "x = ','.join(['abcdefgh' * 1000] * 1000000)",
		"format":        "x = '%s' % ('a' * 1000,)\nfor i in range(30):\n    x = '%s%s' % (x, x)\n",
		"fstring pad":   "for i in range(100000000):\n    x = f'{i:>999}'\n",
		"json grow":     "x = '[' + ','.join(['1'] * 100000) + ']'\ny = []\nwhile True:\n    y.append(json.loads(x))\n",
		"sorted":        "x = sorted(range(1 << 28))",
		"slice keep":    "x = [0] * 2000000\nkeep = []\nwhile True:\n    keep.append(x[:])\n",
		"slice churn":   "x = [0] * 3000000\nwhile True:\n    y = x[:]\n",
		"tuple keep":    "x = tuple([0] * 2000000)\nkeep = []\nwhile True:\n    keep.append(x[1:])\n",
		"result slices": "r = list_tasks()\nkeep = []\nwhile True:\n    keep.append(r[:])\n    keep.append(r['x'] if 'x' in r else r[0])\n",
	} {
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		done := make(chan Result, 1)
		go func() {
			var seen []Call
			done <- Run(context.Background(), src, testTools, echo(&seen), Limits{})
		}()
		select {
		case res := <-done:
			if res.Err == "" {
				t.Errorf("%s: ran to the end", name)
			} else if !strings.Contains(res.Err, "ran too long") && !strings.Contains(res.Err, "too much memory") {
				t.Logf("%s: stopped with %q", name, res.Err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: still running after 30 s", name)
		}
		runtime.ReadMemStats(&m1)
		if held := (int64(m1.HeapAlloc) - int64(m0.HeapAlloc)) >> 20; held > 700 {
			t.Errorf("%s: held %d MB when it was stopped", name, held)
		}
	}
}

// Tool results count against the memory limit too.
func TestToolResultsCountAsMemory(t *testing.T) {
	big := strings.Repeat("x", 1<<20)
	n := 0
	res := Run(context.Background(), "keep = []\nfor i in range(100):\n    keep.append(read_page('u'))\n", testTools,
		func(context.Context, string, string) string { n++; return big }, Limits{MaxCalls: 100, MaxAllocs: 8 << 20})
	if res.Err == "" || n > 9 {
		t.Fatalf("calls = %d, err = %q", n, res.Err)
	}
}

func TestStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	res := Run(ctx, "for i in range(5):\n    read_page('u')\n", testTools, func(context.Context, string, string) string {
		n++
		cancel()
		return "x"
	}, Limits{})
	if n != 1 || res.Err != "stopped" {
		t.Fatalf("calls = %d, err = %q", n, res.Err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	res = Run(ctx, "while True:\n    pass\n", testTools, nil, Limits{MaxSteps: 1 << 60})
	if res.Err != "stopped" || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %q after %v", res.Err, time.Since(start))
	}
}

// A script has nothing but the functions it is given: none of these names exist.
func TestNoWayOut(t *testing.T) {
	for _, name := range []string{"open", "exec", "eval", "compile", "__import__", "os", "sys", "subprocess", "input", "globals", "locals", "load", "time", "socket", "file", "exit"} {
		res, seen := run(t, "x = "+name+"\n")
		if res.Err == "" || len(seen) != 0 {
			t.Errorf("%s is reachable: %+v", name, res)
		}
	}
	// load() is Starlark's own import statement: there is no loader, so it fails.
	res, _ := run(t, `load("other.star", "x")`+"\n")
	if res.Err == "" {
		t.Errorf("load worked: %+v", res)
	}
}

func TestArgsAreValidJSON(t *testing.T) {
	res, seen := run(t, `web_search(query="quote \" and \\ and \n newline", n=10000000000000000000000, t=(1, "a"))`)
	if res.Err != "" || len(seen) != 1 {
		t.Fatalf("%+v", res)
	}
	var a map[string]any
	if err := json.Unmarshal([]byte(seen[0].Args), &a); err != nil || a["query"] != "quote \" and \\ and \n newline" || a["n"] != "10000000000000000000000" {
		t.Fatalf("args %s: %v", seen[0].Args, err)
	}
}

// A tool's result is its text and, when the text is JSON, the data too.
func TestResultIsTextAndData(t *testing.T) {
	var seen []Call
	tools := append([]Tool{{Name: "get_issue", Required: []string{"number"}}, {Name: "page"}}, testTools...)
	call := func(ctx context.Context, name, args string) string {
		switch name {
		case "get_issue":
			return `{"number": 3, "title": "Sync stalls", "body": "A timeout in the gateway.", "labels": ["bug", "ui"]}`
		case "page":
			return "First line\nSecond line with a timeout\nThird"
		}
		return echo(&seen)(ctx, name, args)
	}
	for name, tc := range map[string]struct{ src, want string }{
		"key":         {`i = get_issue(number=3)` + "\n" + `print(i["title"], i["number"] + 1, i["labels"][0], i.get("nope", "-"))`, "Sync stalls 4 bug -\n"},
		"loads too":   {`i = json.loads(get_issue(3))` + "\n" + `print(i["title"])`, "Sync stalls\n"},
		"word in":     {`i = get_issue(3)` + "\n" + `print("timeout" in i, "timeout" in i["body"], "zebra" in i, "title" in i)`, "True True False True\n"},
		"string ways": {`i = get_issue(3)` + "\n" + `print(i.startswith("{"), "timeout" in i.lower(), len(str(i)) > 20, i[:1] == "{")`, "True True True True\n"},
		"print":       {`print(get_issue(3))`, `{"number": 3, "title": "Sync stalls", "body": "A timeout in the gateway.", "labels": ["bug", "ui"]}` + "\n"},
		"fstring":     {`i = get_issue(3)` + "\n" + `print(f"{i['number']}: {i['title']}")`, "3: Sync stalls\n"},
		"list":        {`ts = list_tasks()` + "\n" + `print(len(ts), ts[0]["id"], ts[-1]["title"], [t["id"] for t in ts if t["status"] == "done"])`, `2 t_1 Add export ["t_1"]` + "\n"},
		"list slice":  {`print(len(list_tasks()[:1]))`, "1\n"},
		"items":       {`for k, v in get_issue(3).items():` + "\n" + `    if k == "title":` + "\n" + `        print(v)`, "Sync stalls\n"},
		"text":        {`p = page()` + "\n" + `print(len(p.splitlines()), p[:5], [l for l in p if "timeout" in l], "timeout" in p, "zebra" in p)`, `3 First ["Second line with a timeout"] True False` + "\n"},
		"pass on":     {`i = get_issue(3)` + "\n" + `print(web_search(query=i["title"]))` + "\n" + `print(len(web_search(query=page())) > 30)`, `web_search {"query":"Sync stalls"}` + "\nTrue\n"},
		"tail":        {`page()`, "First line\nSecond line with a timeout\nThird\n"},
		"truth":       {`print(bool(page()), not get_issue(3))`, "True False\n"},
	} {
		res := Run(context.Background(), tc.src, tools, call, Limits{})
		if res.Err != "" || res.Output != tc.want {
			t.Errorf("%s: output %q err %q, want %q", name, res.Output, res.Err, tc.want)
		}
	}
	res := Run(context.Background(), `get_issue(3)["nope"]`, tools, call, Limits{})
	if !strings.Contains(res.Err, `no key "nope"`) || !strings.Contains(res.Err, "number, title, body, labels") {
		t.Errorf("missing key: %q", res.Err)
	}
}

// A connector's tool can be called by its own name when no other tool has that name.
func TestAlias(t *testing.T) {
	tools := []Tool{
		{Name: "mcp_tracker_list_issues", Alias: "list_issues"},
		{Name: "mcp_tracker_get", Alias: "get", Required: []string{"number"}},
		{Name: "mcp_wiki_get", Alias: "get", Required: []string{"page"}},
		{Name: "mcp_x_print", Alias: "print"},
		{Name: "len", Required: []string{"x"}},
		{Name: "mcp_x_json", Alias: "json"},
		{Name: "mcp_x_search", Alias: "web_search"},
		{Name: "web_search", Required: []string{"query"}},
	}
	var seen []Call
	res := Run(context.Background(), "list_issues()\ncall('list_issues')\nmcp_tracker_get(7)\nweb_search('q')\nprint('still print', len('abc'), json.dumps([1]))", tools, echo(&seen), Limits{})
	if res.Err != "" || res.Output != "still print 3 [1]\n" || fmt.Sprint(seen) != `[{mcp_tracker_list_issues {}} {mcp_tracker_list_issues {}} {mcp_tracker_get {"number":7}} {web_search {"query":"q"}}]` {
		t.Fatalf("%+v\nseen %v", res, seen)
	}
	if res := Run(context.Background(), "get(7)", tools, echo(&seen), Limits{}); !strings.Contains(res.Err, "undefined: get") {
		t.Fatalf("an alias two tools share was callable: %+v", res)
	}
}

// Chained comparisons mean what they mean in Python, and the middle is evaluated once.
func TestChainedComparisons(t *testing.T) {
	for src, want := range map[string]string{
		"d = {'number': 7}\nif 1 <= d[\"number\"] <= 12:\n    print('in')":                           "in\n",
		"n = 5\nif (1 <= n <= 12):  # a comment < here\n    print('in')":                             "in\n",
		"n = 5\nprint(not 1 < n < 3, not (1 < n < 9), 1 < n < 9 and 0 < n, 9 < n < 1 or 1 < n < 9)":  "True False True True\n",
		"xs = [1, 5, 20]\nprint([x for x in xs if 2 <= x <= 12], [1 < x < 9 for x in xs])":           "[5] [False, True, False]\n",
		"print(1 < 2 < 3 < 4, 1 < 2 < 3 < 3, 4 > 3 >= 3 == 3 != 2)":                                  "True False True\n",
		"n = 5\nx = 'yes' if 0 < n < 10 else 'no'\nprint(x, 1 << 3 >> 1, n >= 5 > 4.5)":              "yes 4 True\n",
		"def f(n):\n    return 0 < n < 10\nprint(f(5), f(50), (lambda v: 1 < v < 3)(2))":             "True False True\n",
		"print(0 < len('abc') < 5, 1 < (2 if 1 < 2 < 3 else 0) < 3, 1 < [5, 6][int(0 < 1 < 2)] < 9)": "True True True\n",
		"s = 'a < b < c'\nprint(s, \"x\" < \"y\" < \"z\", r'1 < 2 < 3' == '1 < 2 < 3')":              "a < b < c True True\n",
		"print(1 < 2 == True)": "False\n",
		"d = {'a': 1 < 2 < 3, 'b': 3 < 2 < 1}\nprint(d['a'], d['b'], max(1 < 2 < 3, False))": "True False True\n",
	} {
		res, _ := run(t, src)
		if res.Err != "" || res.Output != want {
			t.Errorf("%q: output %q err %q, want %q", src, res.Output, res.Err, want)
		}
	}
	// the middle of a chain is a tool call: it runs once
	res, seen := run(t, "print(0 < len(web_search('q')) < 1000)")
	if res.Err != "" || res.Output != "True\n" || len(seen) != 1 {
		t.Fatalf("%+v, %d calls", res, len(seen))
	}
	// an error still names the right line
	res, _ = run(t, "n = 5\nif 1 <= n <= 12:\n    print(nope)\n")
	if !strings.Contains(res.Err, "line 3") {
		t.Fatalf("line number lost: %q", res.Err)
	}
	for _, src := range []string{"__keep(1, 2)\nprint(__kept(9))", "print(__kept(1))"} {
		if res, _ := run(t, src); res.Err == "" {
			t.Errorf("%q ran: %+v", src, res)
		}
	}
}

func TestFormatSpec(t *testing.T) {
	res, _ := run(t, `print(f"{'x':<4}|{'x':^5}|{'x':*>4}|{5:+d}|{-5:05d}|{255:x}|{1.5:8.3f}|{'hello':.2}|{2:.1f}|{1.0}|{[1]:odd}")`)
	if want := "x   |  x  |***x|+5|-0005|ff|   1.500|he|2.0|1.0|[1]\n"; res.Output != want || res.Err != "" {
		t.Fatalf("got %q err %q\nwant %q", res.Output, res.Err, want)
	}
}
