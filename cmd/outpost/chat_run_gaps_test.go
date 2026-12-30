package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests for programs and tools in a chat that mutation testing (testing/mutate) showed were missing: on which machine
// a program runs and with what, what comes back from it, and what one answer may look up.

// execNode is a connected node that answers command jobs with answer, and remembers what it was sent.
type execNode struct {
	mu    sync.Mutex
	jobs  []JobDispatch
	specs []ExecSpec
	other []string // the other messages it got, by type
}

func (e *execNode) last(t *testing.T) (JobDispatch, ExecSpec) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.jobs) == 0 {
		t.Fatal("no command reached the node")
	}
	return e.jobs[len(e.jobs)-1], e.specs[len(e.specs)-1]
}

func execNodeRig(t *testing.T, c *Controller, id string, answer func(JobDispatch, ExecSpec) JobResult) *execNode {
	t.Helper()
	e := &execNode{}
	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conns <- conn
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(64 << 20)
	c.mu.Lock()
	c.liveLocked(id).conn = &nodeConn{conn: <-conns}
	c.mu.Unlock()
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			if env.Type != "job.dispatch" {
				e.mu.Lock()
				e.other = append(e.other, env.Type)
				e.mu.Unlock()
				continue
			}
			var jd JobDispatch
			json.Unmarshal(env.Body, &jd)
			var spec ExecSpec
			json.Unmarshal(jd.Spec, &spec)
			e.mu.Lock()
			e.jobs, e.specs = append(e.jobs, jd), append(e.specs, spec)
			e.mu.Unlock()
			res := answer(jd, spec)
			res.JobID = jd.JobID
			rb, _ := json.Marshal(res)
			c.handleNodeMessage(id, &Envelope{Type: "job.result", Body: rb})
		}
	}()
	return e
}

func execDone(out ExecOutput, files ...FileEntry) JobResult {
	b, _ := json.Marshal(out)
	return JobResult{Status: "succeeded", Output: b, Files: files}
}

// runCtl is a controller with exec nodes lin (confines files) and win (does not), and an admin's chat that runs code.
func runCtl(t *testing.T) (*Controller, *Chat) {
	t.Helper()
	c := chatController(t)
	delete(c.nodes, "n")
	c.peekLiveLocked("n").conn = nil
	c.users = []*User{{ID: adminID, Role: roleAdmin}, {ID: "u1", Role: roleUser}}
	py := []ToolInfo{{Name: "python", Cmd: "python3", Path: "/opt/python3"}, {Name: "go", Cmd: "go"}}
	c.nodes["lin"] = &NodeRec{ID: "lin", Name: "lin", ExecEnabled: true, Hello: &Hello{OS: "linux", Shell: shellSh, Tools: append(slices.Clone(py), ToolInfo{Name: "uv"}), SandboxLayers: []string{"landlock v4"}}}
	c.nodes["win"] = &NodeRec{ID: "win", Name: "win", ExecEnabled: true, Hello: &Hello{OS: "windows", Shell: "powershell", Tools: py}}
	c.liveLocked("lin").hb, c.liveLocked("win").hb = &Heartbeat{}, &Heartbeat{}
	ch := putChat(c, &Chat{ID: "chat_r", Owner: adminID, RunCode: true})
	return c, ch
}

func runCall(lang, code string) string {
	b, _ := json.Marshal(map[string]string{"language": lang, "code": code})
	return string(b)
}

func TestProgramRunsWhereAndWithWhat(t *testing.T) {
	c, ch := runCtl(t)
	ok := func(JobDispatch, ExecSpec) JobResult { return execDone(ExecOutput{StdoutTail: "hi\n"}) }
	lin, win := execNodeRig(t, c, "lin", ok), execNodeRig(t, c, "win", ok)
	var told []string
	r := c.newCodeRunner(ch, func(n string) { told = append(told, n) })
	if got := fmt.Sprint(r.langs()["sh"], len(r.langs()["python"]), len(r.langs()["go"])); got != "[lin] 2 2" {
		t.Errorf("languages: %s", got)
	}
	r.setOutside() // the answer read a web page: only the machine that keeps programs in their folder will do
	for _, tc := range []struct {
		lang string
		argv []string
		file string
	}{{"python3", []string{"/opt/python3", "main.py"}, "main.py"}, {"golang", []string{"go", "run", "main.go"}, "main.go"}, {"shell", []string{"sh", "main.sh"}, "main.sh"}} {
		out := r.run(t.Context(), runCall(tc.lang, "x = 1"))
		jd, spec := lin.last(t)
		if !strings.HasPrefix(out, "Ran on lin. Exit code 0.\nstdout:\nhi\n") || !slices.Equal(spec.Argv, tc.argv) || jd.Inputs[0].Path != tc.file || spec.Network != "deny" || !slices.Equal(jd.Collect, []string{"out/*"}) {
			t.Errorf("%s: %q, %+v, first file %s", tc.lang, out, spec, jd.Inputs[0].Path)
		}
	}
	if len(told) != 3 || told[0] != "lin" || len(win.jobs) != 0 {
		t.Errorf("shown %v, %d on the open machine", told, len(win.jobs))
	}
	if runs := r.done(); len(runs) != 3 || runs[0].Lang != "python" || runs[0].Node != "lin" || runs[0].Code != "x = 1" {
		t.Errorf("kept %+v", runs)
	}
	// The network: only when the owner opened it for this chat, and never once the answer holds outside text.
	c.settings.OwnNet = ownNetChat
	ch.NetOpen = true
	r = c.newCodeRunner(ch, nil)
	r.run(t.Context(), runCall("sh", "x"))
	if _, spec := lin.last(t); spec.Network != "allow" {
		t.Errorf("the owner opened the network: %q", spec.Network)
	}
	r.setOutside()
	r.run(t.Context(), runCall("sh", "x"))
	if _, spec := lin.last(t); spec.Network != "deny" {
		t.Errorf("open for an answer with outside text: %q", spec.Network)
	}
	// The machine with nothing to do goes first.
	c.mu.Lock()
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "lin", Kind: "exec", Status: "running"}
	c.mu.Unlock()
	r = c.newCodeRunner(ch, nil)
	if out := r.run(t.Context(), runCall("go", "x")); !strings.HasPrefix(out, "Ran on win.") {
		t.Errorf("the busy one was picked: %q", out)
	}
	// No machine that confines files is left: nothing runs, and the reason fits.
	c.nodes["lin"].Hello.SandboxLayers = nil
	r = c.newCodeRunner(ch, nil)
	r.setOutside()
	n := len(win.jobs) + len(lin.jobs)
	if out := r.run(t.Context(), runCall("go", "x")); !strings.Contains(out, "holds text from the web") {
		t.Errorf("%q", out)
	}
	ch.RunCodeAuto = true
	r = c.newCodeRunner(ch, nil)
	if out := r.run(t.Context(), runCall("go", "x")); !strings.Contains(out, "on by default in this chat") || !r.quiet() {
		t.Errorf("%q", out)
	}
	if len(win.jobs)+len(lin.jobs) != n {
		t.Fatal("a program ran on a machine that cannot confine it")
	}
	ch.RunCodeAuto, ch.Owner = false, "u1"
	if r = c.newCodeRunner(ch, nil); len(r.langs()) != 0 || r.quiet() {
		t.Errorf("a plain account's programs could run on %v", r.langs())
	}
	if len(c.newCodeRunner(putChat(c, &Chat{ID: "a", Owner: adminID, RunCode: true}), nil).langs()) != 3 {
		t.Error("an admin's cannot")
	}
}

func TestWhatAProgramGives(t *testing.T) {
	c, ch := runCtl(t)
	var res JobResult
	lin := execNodeRig(t, c, "lin", func(JobDispatch, ExecSpec) JobResult { return res })
	delete(c.nodes, "win")
	file := func(name, data string) FileEntry { return inlineEntry(name, []byte(data)) }
	r := c.newCodeRunner(ch, nil)
	run := func() string { t.Helper(); r.runs = nil; return r.run(t.Context(), runCall("sh", "x")) }

	res = execDone(ExecOutput{ExitCode: 3, StderrTail: " boom ", SandboxDenied: true, SandboxNote: "no network"}, file("out/.keep", ""), file("out/a.txt", "A"), file(`out/..\..\b?.csv`, "B"),
		FileEntry{Path: "out/big.bin", Blob: true, Bytes: 9 << 20}, FileEntry{Path: "out/odd", InlineB64: "%%"}, file("out/broken.docx", "not a zip"))
	out := run()
	for _, want := range []string{"Exit code 3.", "The sandbox seems to have blocked something", "no network", "(nothing on stdout)", "stderr:\nboom\n", "out/a.txt (1 B)", "out/.._.._b_.csv",
		"Not returned: big.bin (too big to return), odd", "Problem: out/broken.docx would not open properly"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, ".keep") {
		t.Errorf("the placeholder is shown: %q", out)
	}
	fs := r.done()[0].Files
	if len(fs) != 3 || string(mustRead(t, filepath.Join(ch.runsDir(), fs[0].File))) != "A" {
		t.Errorf("kept %+v", fs)
	}
	// The files that stayed on the node are deleted there, not left for its cleaner.
	for i := 0; ; i++ {
		lin.mu.Lock()
		got := strings.Join(lin.other, " ")
		lin.mu.Unlock()
		if got != "" {
			break
		}
		if i > 1000 {
			t.Fatal("the node was not told to delete the files left behind")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Nothing went wrong: none of those lines.
	res = execDone(ExecOutput{StdoutTail: "fine"})
	if out = run(); out != "Ran on lin. Exit code 0.\nstdout:\nfine\n" {
		t.Errorf("a plain run: %q", out)
	}
	// The next run finds the files of this answer's earlier runs, sorted, after the program.
	jd, _ := lin.last(t)
	var in []string
	for _, f := range jd.Inputs {
		in = append(in, f.Path)
	}
	if got := strings.Join(in, " "); got != "main.sh out/.keep out/.._.._b_.csv out/a.txt out/broken.docx" && got != "main.sh out/.keep out/a.txt out/broken.docx" {
		t.Errorf("sent along: %s", got)
	}
	var many []FileEntry
	for i := 0; i <= maxRunFiles; i++ {
		many = append(many, file(fmt.Sprintf("out/f%d", i), "x"))
	}
	res = execDone(ExecOutput{}, append(many, file("out/huge", strings.Repeat("x", maxRunFile+1)))...)
	if out = run(); len(r.done()[0].Files) != maxRunFiles || !strings.Contains(out, fmt.Sprintf("Not returned: f%d, huge", maxRunFiles)) {
		t.Errorf("limits: %d files, %q", len(r.done()[0].Files), out)
	}
	for _, tc := range []struct {
		res  JobResult
		want string
	}{{JobResult{Status: "timed_out"}, "Stopped after the 60-second limit."}, {JobResult{Status: "failed", Error: errf("x", false, "timed out")}, "Stopped after the "},
		{JobResult{Status: "failed", Error: errf("x", false, "no such program")}, "no such program"}} {
		res = tc.res
		want := strings.Replace(tc.want, "60", fmt.Sprint(int(chatRunTimeout.Seconds())), 1)
		if out = run(); !strings.HasPrefix(out, "Error: the program did not finish on lin: ") || !strings.Contains(out, want) || !strings.Contains(r.done()[0].Error, want) {
			t.Errorf("%+v: %q", tc.res, out)
		}
	}
	for _, bad := range []string{"{", runCall("sh", "  "), runCall("sh", strings.Repeat("x", maxRunCode+1))} {
		if out := r.run(t.Context(), bad); !strings.HasPrefix(out, "Error: the ") {
			t.Errorf("%.40s: %q", bad, out)
		}
	}
}

func TestFilesAProgramCanOpen(t *testing.T) {
	c, ch := runCtl(t)
	put := func(name, data string) {
		os.MkdirAll(ch.docsDir(), 0o700)
		if err := os.WriteFile(filepath.Join(ch.docsDir(), name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("1.txt", "old text")
	put("1.orig", "old bytes")
	put("2.txt", "new text")
	put("2.orig", "new bytes")
	put("3.txt", "a,b")
	put("3.orig", "a;b")
	put("4.txt", "notes")
	ch.Messages = []ChatMsg{{Role: "user", Docs: []DocInfo{{Name: "my plan.docx", Kind: "docx", File: "1.txt", Orig: "1.orig"}}},
		{Role: "user", Docs: []DocInfo{{Name: "my plan.docx", Kind: "docx", File: "2.txt", Orig: "2.orig"}, {Name: "t.csv", Kind: "csv", File: "3.txt", Orig: "3.orig"}, {Name: "n.txt", Kind: "text", File: "4.txt"},
			{Name: "gone.pdf", Kind: "pdf", File: "9.txt"}, {Name: "sly.pdf", Kind: "pdf", Orig: `..\x`}}}}
	r := c.newCodeRunner(ch, nil)
	got := map[string]string{}
	for _, f := range r.inputs {
		b, _ := base64.StdEncoding.DecodeString(f.InlineB64)
		got[f.Path] = string(b)
		if f.SHA256 != sha256Hex(b) || f.Bytes != int64(len(b)) {
			t.Errorf("%s: wrong sum or size", f.Path)
		}
	}
	want := map[string]string{"files/my_plan.docx": "new bytes", "files/my_plan.docx.txt": "new text", "files/t.csv": "a;b", "files/n.txt": "notes"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("files %v\nwant  %v", got, want)
	}
	if len(r.names) != len(want) {
		t.Errorf("told of %v", r.names)
	}
	tool, _ := r.tool()
	c.liveLocked("lin").conn = &nodeConn{}
	if tool, _ = r.tool(); !strings.Contains(tool.Description, "Languages available now: go, python, sh.") || !strings.Contains(tool.Description, "attached files are at: files/my_plan.docx, files/my_plan.docx.txt, files/t.csv, files/n.txt") || strings.Contains(tool.Description, "openpyxl") {
		t.Errorf("%s", tool.Description)
	}
	c.nodes["lin"].Hello.Tools = append(c.nodes["lin"].Hello.Tools, ToolInfo{Name: pyLibsToolName})
	r.names = nil
	if tool, _ = r.tool(); !strings.Contains(tool.Description, "openpyxl") || strings.Contains(tool.Description, "attached files") {
		t.Errorf("%s", tool.Description)
	}
}

func TestCarriedFilesHaveALimit(t *testing.T) {
	r := &codeRunner{}
	half := make([]byte, maxRunCarry/2)
	r.keep("a", half)
	r.keep("a", half) // the same file again takes its own place
	r.keep("b", half)
	r.keep("c", []byte("x"))
	if len(r.carry) != 2 || r.carryBytes != maxRunCarry || r.carry["c"] != nil {
		t.Errorf("%d files, %d bytes", len(r.carry), r.carryBytes)
	}
	r.keep("a", []byte("x"))
	if r.keep("c", []byte("x")); len(r.carry) != 3 || r.carryBytes != maxRunCarry/2+2 {
		t.Errorf("%d files, %d bytes", len(r.carry), r.carryBytes)
	}
	for in, want := range map[string]string{"a b-c_d.é1": "a b-c_d.é1", "a/b\\c\"d\n": "a_b_c_d_", " . ": "file", "": "file", strings.Repeat("x", 101) + ".csv": strings.Repeat("x", 96) + ".csv"} {
		if got := runFileName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if clipTail("abc", 3) != "abc" || clipTail("abcd", 3) != "…bcd" || clipTail("aéb", 2) != "…b" {
		t.Error("the end of a long output")
	}
}

func TestRunSummaries(t *testing.T) {
	if runsSummary(nil) != "" {
		t.Error("no runs")
	}
	s := runsSummary([]CodeRun{{Lang: "go", Error: "No node", Stdout: "x"}, {Lang: "sh", Node: "a", Exit: 2, Stdout: " 1\n2 "}, {Lang: "sh", Node: "a"}})
	if s != "\n\n[Code run for this answer:\n- go on no node: No node\n- sh on a: exit 2, output: 1 / 2\n- sh on a: exit 0]" {
		t.Errorf("%q", s)
	}
	for in, want := range map[string]string{
		"Before" + s + "\n\nAfter":               "Before\n\nAfter",
		s:                                        s, // nothing but the copy
		"[Code run for this answer:\n- x\nmore]": "[Code run for this answer:\n- x\nmore]",
		"[Code run for this answer:\n- x]\n- y]": "",
	} {
		if want == "" {
			want = in
		}
		if got := stripFakeRunSummary(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestRunFilesAreServedSafely(t *testing.T) {
	g := newChatRig(t)
	ch := putChat(g.c, &Chat{ID: "f", Owner: "uB"})
	os.MkdirAll(ch.runsDir(), 0o700)
	for name, want := range map[string]struct{ ctype, disp string }{"run_1-a.png": {"image/png", ""}, "run_1-a.JPG": {"image/jpeg", ""}, "run_1-t.csv": {"text/plain; charset=utf-8", ""}, "run_1-d.json": {"text/plain; charset=utf-8", ""},
		"run_1-p.html": {"text/plain; charset=utf-8", ""}, "run_1-my-x.bin": {"application/octet-stream", `attachment; filename="my-x.bin"`}} {
		if err := os.WriteFile(filepath.Join(ch.runsDir(), name), []byte("DATA"), 0o600); err != nil {
			t.Fatal(err)
		}
		w := g.call("GET", "/api/chats/f/run-file?file="+name, "", "sB")
		h := w.Header()
		if w.Code != 200 || w.Body.String() != "DATA" || h.Get("Content-Type") != want.ctype || h.Get("Content-Disposition") != want.disp || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %v", name, w.Code, h)
		}
	}
	if w := g.call("GET", "/api/chats/f/run-file?download=1&file=run_1-a.png", "", "sB"); w.Header().Get("Content-Disposition") != `attachment; filename="a.png"` {
		t.Errorf("download: %v", w.Header())
	}
	for _, f := range []string{"", ".", "/", "nope", ".."} {
		g.want(t, 404, "GET", "/api/chats/f/run-file?file="+f, "", "sB")
	}
	if out := g.want(t, 200, "POST", "/api/chats/f/runcode", `{"on":true}`, "sB"); !strings.Contains(out, `"langs"`) {
		t.Error(out)
	}
	if d := onDisk(t, g.c, "f"); !d.RunCode || d.RunCodeAuto {
		t.Error("the choice was not saved")
	}
}

// A search engine is sent what the person typed, not the text of the file they attached or the message they quoted.
func TestSearchQueryLeavesDocumentsOut(t *testing.T) {
	var asked []string
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.FormValue("q"))
		fmt.Fprint(w, ddgPage)
	}))
	c := &Controller{}
	msgs := []ChatMsg{{ID: "a", Role: "assistant", Text: "Your salary is 100"},
		{Role: "user", Text: "is this\nnormal?", ReplyTo: "a", Docs: []DocInfo{{Name: "pay.pdf"}}}}
	h := chatHistoryDocs(msgs, nil, func(DocInfo) string { return "confidential" })
	if !strings.Contains(h[2].Content, "confidential") || !strings.Contains(h[2].Content, "salary") {
		t.Fatalf("the model is not told: %q", h[2].Content)
	}
	h2, st := c.searchOnce(t.Context(), h, 0)
	if len(asked) != 1 || asked[0] != "is this normal?" {
		t.Fatalf("sent to the search engine: %q", asked)
	}
	if !st.tainted() || h2[2].Content == h[2].Content || !strings.HasPrefix(h2[2].Content, h[2].Content) {
		t.Errorf("results: %q", h2[2].Content)
	}
	if h2, _ = c.searchOnce(t.Context(), []ChatMessage{{Role: "system", Content: "s"}}, 0); len(asked) != 1 || len(h2) != 1 {
		t.Error("searched for nothing")
	}
	c.searchOnce(t.Context(), hist(strings.Repeat("word ", 100)), 0)
	if len(asked[1]) > 210 {
		t.Errorf("%d characters sent", len(asked[1]))
	}
}

func TestPagesAnAnswerMayOpen(t *testing.T) {
	for in, want := range map[string]string{" HTTPS://Example.COM/A/?q=1#top. ": "https://example.com/A/?q=1", "https://example.com/": "https://example.com", "notes.txt": "", "%zz": ""} {
		if got := pageKey(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	c := &Controller{}
	st := &webStats{}
	blocked := func(ctx context.Context, u string) bool { t.Helper(); return c.pageBlocked(ctx, st, u) }
	bg := context.Background()
	if blocked(bg, "https://evil.example/") {
		t.Error("nothing from outside yet")
	}
	st.seedUserURLs("see https://example.org/a.", "and (https://example.org/b)")
	st.seedUserURLs("https://example.org/c")
	st.addFound([]searchResult{{URL: "https://found.example/1"}})
	st.addFound([]searchResult{{URL: "https://found.example/2"}})
	marks := map[string]context.Context{"the answer": bg}
	pj := &projectCtx{ws: &webStats{outside: true}, reads: newProjectReads("")}
	marks["the project"] = context.WithValue(bg, projectCtxKey{}, pj)
	ct := &clusterTools{c: c}
	ct.setTainted()
	marks["a connector"] = context.WithValue(bg, clusterKey{}, ct)
	for what, ctx := range marks {
		st.outside = what == "the answer"
		for _, u := range []string{"https://example.org/a", "https://example.org/b", "https://example.org/c", "https://found.example/1", "https://found.example/2/"} {
			if blocked(ctx, u) {
				t.Errorf("%s: %s refused", what, u)
			}
		}
		if !blocked(ctx, "https://evil.example/?d=secret") || !blocked(ctx, "") || !blocked(ctx, "https://example.org/other") {
			t.Errorf("%s holds outside text, and any address could be opened", what)
		}
	}
}

func TestWebNotes(t *testing.T) {
	for want, st := range map[string]webStats{
		"":                      {},
		"Web search failed: no": {problem: "no"},
		"Searched the web with the web (1 search).":                                  {searches: 1},
		"Searched the web with X (2 searches, 1 page read). Some lookups failed: no": {searches: 2, pages: 1, engine: "X", problem: "no"},
	} {
		if got := st.note(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	st := &webStats{}
	n := 0
	st.onTaint = func() { n++ }
	st.taint()
	st.taint()
	st.fail("first")
	st.fail("second")
	if n != 1 || !st.tainted() || st.problem != "first" {
		t.Errorf("told %d times, %+v", n, st)
	}
	if (*webStats)(nil).tainted() || !(&webStats{pages: 1}).tainted() || !(&webStats{searches: 1}).tainted() || (&webStats{runs: 1}).tainted() {
		t.Error("tainted")
	}
	(*webStats)(nil).taint()
}

func TestToolResultsAreCut(t *testing.T) {
	text := "0123456789"
	for _, tc := range []struct {
		start, max int
		want       string
	}{{0, 10, text}, {0, 4, "0123\n[Cut: showing characters 1-4 of 10; call read_page again with start=4 for the rest.]"},
		{4, 3, "[Showing characters 5-7 of 10.]\n456\n[Cut: showing characters 5-7 of 10; call read_page again with start=7 for the rest.]"},
		{7, 3, "[Showing characters 8-10 of 10, the end of the page.]\n789"}, {10, 20, text}, {-1, 20, text}} {
		if got := clipPage(text, tc.start, tc.max); got != tc.want {
			t.Errorf("from %d, %d: %q", tc.start, tc.max, got)
		}
	}
	long := strings.Repeat("x", chatToolKeepMin*3)
	msgs := []ChatMessage{{Role: "user", Content: long}, {Role: "tool", Content: long}, {Role: "tool", Content: "short"}, {Role: "tool", Content: long}}
	msgs[0].ToolCalls = []WireToolCall{toolCallOf("1", "x", "12345")}
	if n := chatChars(msgs); n != 3*len(long)+5+4*16+5+32 {
		t.Errorf("%d characters", n)
	}
	total := chatChars(msgs)
	shrinkToolResults(msgs, total)
	if len(msgs[1].Content) != len(long) {
		t.Error("cut though it fits")
	}
	shrinkToolResults(msgs, total-100)
	if n := chatChars(msgs); n > total-100 || n < total-100-10 || len(msgs[1].Content) == len(long) || len(msgs[3].Content) != len(long) || msgs[0].Content != long {
		t.Errorf("the oldest result gives just enough: %d of %d", n, total-100)
	}
	shrinkToolResults(msgs, 0)
	if msgs[0].Content != long || msgs[2].Content != "short" || len(msgs[1].Content) < chatToolKeepMin || !strings.HasSuffix(msgs[3].Content, toolCutNote) {
		t.Error("cut too far")
	}
}

// loopWith runs the tool loop with outs as the model's replies and returns the requests it made.
func loopWith(t *testing.T, c *Controller, ctx context.Context, ts chatToolset, h []ChatMessage, errs []error, outs ...*InferenceOutput) (*InferenceOutput, *webStats, error, []InferenceSpec) {
	t.Helper()
	var seen []InferenceSpec
	out, st, err := c.chatWithToolset(ctx, scriptedInfer(outs, errs, &seen), h, 8192, 1024, ts)
	return out, st, err, seen
}

func TestToolLoopWhenThingsGoWrong(t *testing.T) {
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, ddgPage) }))
	c := &Controller{}
	bg := context.Background()
	call := func(names ...string) *InferenceOutput {
		o := &InferenceOutput{}
		for i, n := range names {
			o.ToolCalls = append(o.ToolCalls, toolCallOf(fmt.Sprint("c", i), n, `{"query":"x"}`))
		}
		return o
	}
	web := chatToolset{web: true}
	unread := errors.New("failed to parse tool call")
	if !toolCallParseError(unread) {
		t.Fatal("the rig's error is not the one the loop looks for")
	}
	if _, _, err, _ := loopWith(t, c, bg, web, hist("q"), []error{unread}, nil); !errors.Is(err, errAgentUnsupported) {
		t.Errorf("a model that cannot call tools: %v", err)
	}
	// llama-server lost a call that it had seen (llama.cpp issue 36078): the model can call tools, so it is asked once more.
	dropped := errf("inference_failed", false, "model server: Invalid diff: now finding less tool calls!")
	if out, _, err, seen := loopWith(t, c, bg, web, hist("q"), []error{dropped}, nil, call("web_search"), &InferenceOutput{Text: "ok"}); err != nil || out.Text != "ok" || len(seen) != 3 || len(seen[1].Tools) == 0 {
		t.Errorf("a dropped call, then a good one: %v %+v after %d requests", err, out, len(seen))
	}
	if _, _, err, seen := loopWith(t, c, bg, web, hist("q"), []error{dropped, dropped}, nil, nil); !errors.Is(err, errAgentUnsupported) || len(seen) != 2 {
		t.Errorf("dropped twice: %v after %d requests", err, len(seen))
	}
	// Later on it is told, a set number of times.
	out, _, err, seen := loopWith(t, c, bg, web, hist("q"), []error{nil, unread}, call("web_search"), nil, &InferenceOutput{Text: "ok"})
	if err != nil || out.Text != "ok" || !strings.HasPrefix(seen[2].Messages[len(seen[2].Messages)-1].Content, "Your last tool call could not be read.") {
		t.Errorf("%v %+v", err, out)
	}
	errs := []error{nil}
	for i := 0; i <= maxToolParseRetries; i++ {
		errs = append(errs, unread)
	}
	if _, _, err, seen = loopWith(t, c, bg, web, hist("q"), errs, call("web_search")); !errors.Is(err, unread) || len(seen) != maxToolParseRetries+2 {
		t.Errorf("%v after %d requests", err, len(seen))
	}
	if _, _, err, _ = loopWith(t, c, bg, web, hist("q"), []error{errors.New("node lost")}, nil); err == nil || err.Error() != "node lost" {
		t.Errorf("%v", err)
	}
	// Tools that do not exist, again and again: the caller answers without tools.
	if _, _, err, _ = loopWith(t, c, bg, web, hist("q"), nil, call("nope"), call("nope")); !errors.Is(err, errAgentUnsupported) {
		t.Errorf("%v", err)
	}
	if out, _, err, seen = loopWith(t, c, bg, web, hist("q"), nil, call("nope", "web_search"), call("nope"), &InferenceOutput{Text: "ok"}); err != nil || out.Text != "ok" || seen[1].Messages[3].Content != "Error: unknown tool nope." {
		t.Errorf("one wrong name does not end it: %v", err)
	}
	// Every call gets a result; only the first few run.
	many := make([]string, maxChatToolCalls+1)
	for i := range many {
		many[i] = "web_search"
	}
	calls := call(many...)
	for i := range calls.ToolCalls { // the same search twice would only be answered once
		calls.ToolCalls[i].Function.Arguments = fmt.Sprintf(`{"query":"q%d"}`, i)
	}
	_, st, _, seen := loopWith(t, c, bg, web, hist("q"), nil, calls, &InferenceOutput{Text: "ok"})
	m := seen[1].Messages
	if st.searches != maxChatToolCalls || len(m) != 3+len(many) || !strings.HasPrefix(m[len(m)-1].Content, "Error: only ") || m[len(m)-1].ToolCallID != fmt.Sprint("c", maxChatToolCalls) {
		t.Errorf("%d searches, last result %q", st.searches, m[len(m)-1].Content)
	}
	// Stopped in the middle.
	ctx, cancel := context.WithCancel(bg)
	flag := &outsideFlag{}
	ctx = context.WithValue(ctx, outsideKey{}, flag)
	n := 0
	_, _, err = c.chatWithToolset(ctx, func(context.Context, InferenceSpec) (*InferenceOutput, error) {
		if n++; n == 2 {
			cancel()
		}
		return call("web_search"), nil
	}, hist("q"), 8192, 1024, web)
	if !errors.Is(err, context.Canceled) || n != 2 {
		t.Errorf("%v after %d requests", err, n)
	}
	if !flag.get() {
		t.Error("the answer read the web, and is not marked")
	}
	flag = &outsideFlag{}
	if loopWith(t, c, context.WithValue(bg, outsideKey{}, flag), web, hist("q"), nil, &InferenceOutput{Text: "ok"}); flag.get() {
		t.Error("marked without having read anything")
	}
}

// Text from outside in the answer sends its programs to a machine that confines them, whichever way it got in.
func TestOutsideTextConfinesPrograms(t *testing.T) {
	useSearchStubs(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, ddgPage) }))
	runIt := &InferenceOutput{ToolCalls: []WireToolCall{toolCallOf("r", "run_code", runCall("python", "x"))}}
	search := &InferenceOutput{ToolCalls: []WireToolCall{toolCallOf("s", "web_search", `{"query":"x"}`)}}
	done := &InferenceOutput{Text: "ok"}
	set := &outsideFlag{}
	set.set()
	for what, tc := range map[string]struct {
		ctx  func(context.Context) context.Context
		chat func(*Chat)
		outs []*InferenceOutput
		want bool
	}{
		"nothing":  {nil, nil, []*InferenceOutput{runIt, done}, false},
		"a search": {nil, nil, []*InferenceOutput{search, runIt, done}, true},
		"the project": {func(ctx context.Context) context.Context {
			return context.WithValue(ctx, projectCtxKey{}, &projectCtx{ws: &webStats{outside: true}, reads: newProjectReads("")})
		}, nil, []*InferenceOutput{runIt, done}, true},
		"the mark":        {func(ctx context.Context) context.Context { return context.WithValue(ctx, outsideKey{}, set) }, nil, []*InferenceOutput{runIt, done}, true},
		"an earlier turn": {nil, func(ch *Chat) { ch.Messages = []ChatMsg{{Role: "assistant", Text: "x", Outside: true}} }, []*InferenceOutput{runIt, done}, true},
	} {
		c := chatController(t)
		ch := putChat(c, &Chat{ID: "c", RunCode: true})
		if tc.chat != nil {
			tc.chat(ch)
		}
		r := c.newCodeRunner(ch, nil)
		r.stub = func(string, string) (*ExecOutput, map[string][]byte, error) { return &ExecOutput{}, nil, nil }
		tool, _ := r.tool()
		ctx := t.Context()
		if tc.ctx != nil {
			ctx = tc.ctx(ctx)
		}
		if _, _, err, _ := loopWith(t, c, ctx, chatToolset{web: true, run: r, runTool: tool}, hist("q"), nil, tc.outs...); err != nil {
			t.Fatal(err)
		}
		if len(r.done()) != 1 || r.confinedOnly != tc.want {
			t.Errorf("%s: %d runs, confined %v", what, len(r.done()), r.confinedOnly)
		}
	}
}

func TestAnswerWithRunNotes(t *testing.T) {
	c := chatController(t)
	ch := putChat(c, &Chat{ID: "c", RunCode: true})
	r := c.newCodeRunner(ch, nil)
	r.stub = func(string, string) (*ExecOutput, map[string][]byte, error) { return nil, nil, errors.New("gone") }
	unread := errors.New("failed to parse tool call")
	fail := func(context.Context, InferenceSpec) (*InferenceOutput, error) { return nil, unread }
	if _, note, ran, err := c.answerWithRun(t.Context(), fail, "qwen3-8b", hist("q"), 8192, 1024, r); ran || err != nil || !strings.Contains(note, "cannot call tools") {
		t.Errorf("%v %q %v", ran, note, err)
	}
	ch.RunCodeAuto = true // nobody asked for programs: nothing to explain
	if _, note, ran, _ := c.answerWithRun(t.Context(), fail, "qwen3-8b", hist("q"), 8192, 1024, r); ran || note != "" {
		t.Errorf("%v %q", ran, note)
	}
	lost := func(context.Context, InferenceSpec) (*InferenceOutput, error) { return nil, errors.New("node lost") }
	if _, _, ran, err := c.answerWithRun(t.Context(), lost, "qwen3-8b", hist("q"), 8192, 1024, r); !ran || err == nil {
		t.Errorf("a real failure: %v %v", ran, err)
	}
	if out := r.run(t.Context(), runCall("python", "x")); !strings.Contains(out, "did not finish on stub: gone") || r.done()[0].Error == "" {
		t.Errorf("%q", out)
	}
	// Web tools beside it only with local search on, and not for a chat an MCP tool started.
	for _, tc := range []struct {
		on, noWeb bool
		via       string
		want      int
	}{{true, false, "local", 3}, {true, true, "local", 1}, {true, false, "claude", 1}, {false, false, "local", 1}} {
		c.settings.ChatWebSearch, c.settings.ChatSearchWith, r.noWeb = tc.on, tc.via, tc.noWeb
		var seen []InferenceSpec
		c.answerWithRun(t.Context(), scriptedInfer([]*InferenceOutput{{Text: "x"}}, nil, &seen), "qwen3-8b", hist("q"), 8192, 1024, r)
		if len(seen) != 1 || len(seen[0].Tools) != tc.want {
			t.Errorf("%+v: %d tools", tc, len(seen[0].Tools))
		}
	}
}
