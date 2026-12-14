package main

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The model calls run_code, sees the output and a returned file, and answers;
// the run is kept with its file, and later turns see a summary of it.
func TestChatRunCodeLoop(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_r", RunCode: true, dir: c.chatsDir(), Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "sum 1..100"}}}
	run := c.newCodeRunner(ch, nil)
	if run == nil {
		t.Fatal("run code on, but no runner")
	}
	var gotCode string
	run.stub = func(lang, code string) (*ExecOutput, map[string][]byte, error) {
		gotCode = code
		return &ExecOutput{ExitCode: 0, StdoutTail: "5050\n"}, map[string][]byte{"chart.svg": []byte("<svg/>")}, nil
	}
	tool, ok := run.tool()
	if !ok || !strings.Contains(tool.Description, "python") {
		t.Fatalf("tool = %+v ok=%v", tool, ok)
	}
	var seen []InferenceSpec
	infer := scriptedInfer([]*InferenceOutput{
		{ToolCalls: []WireToolCall{toolCallOf("c1", "run_code", `{"language":"python","code":"print(sum(range(101)))"}`)}},
		{Text: "The sum is 5050."},
	}, nil, &seen)
	out, _, ran, err := c.answerWithRun(context.Background(), infer, "qwen3-8b", hist("sum 1..100"), 8192, 1024, run)
	if err != nil || !ran || out.Text != "The sum is 5050." {
		t.Fatalf("out=%+v ran=%v err=%v", out, ran, err)
	}
	if gotCode != "print(sum(range(101)))" {
		t.Fatalf("code = %q", gotCode)
	}
	if len(seen) != 2 || !strings.Contains(seen[0].Messages[0].Content, "run_code") {
		t.Fatalf("first request lacks the run_code system note: %+v", seen)
	}
	last := seen[1].Messages[len(seen[1].Messages)-1]
	if last.Role != "tool" || !strings.Contains(last.Content, "5050") || !strings.Contains(last.Content, "out/chart.svg") {
		t.Fatalf("tool result = %+v", last)
	}
	runs := run.done()
	if len(runs) != 1 || runs[0].Node != "stub" || len(runs[0].Files) != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	// The next run of this answer finds the file in out/ again; a later file of the same name replaces it, and
	// the carried files stop at maxRunCarry.
	if !strings.Contains(last.Content, "in out/ again") {
		t.Fatalf("the tool result does not say the files stay: %q", last.Content)
	}
	has := func(name, want string) bool {
		for _, in := range run.runInputs("main.py", "x") {
			if in.Path == name {
				b, _ := base64.StdEncoding.DecodeString(in.InlineB64)
				return string(b) == want
			}
		}
		return false
	}
	if !has("out/chart.svg", "<svg/>") {
		t.Fatalf("out/chart.svg not carried: %+v", run.runInputs("main.py", "x"))
	}
	run.keep("chart.svg", []byte("<svg v2/>"))
	run.keep("../evil", []byte("x"))
	run.keep(".hidden", []byte("x"))
	run.keep("huge.bin", make([]byte, maxRunCarry))
	if !has("out/chart.svg", "<svg v2/>") || has("out/huge.bin", "") || len(run.runInputs("main.py", "x")) != 3 {
		t.Fatalf("carry = %+v", run.runInputs("main.py", "x"))
	}
	if b, err := os.ReadFile(filepath.Join(ch.runsDir(), runs[0].Files[0].File)); err != nil || string(b) != "<svg/>" {
		t.Fatalf("file %v %q", err, b)
	}
	h := chatHistoryDocs([]ChatMsg{{Role: "user", Text: "q"}, {Role: "assistant", Text: "a", Runs: runs}}, nil, nil)
	if !strings.Contains(h[2].Content, "python on stub: exit 0, output: 5050") || !strings.Contains(h[2].Content, "wrote out/chart.svg") {
		t.Fatalf("history = %q", h[2].Content)
	}

	// The file is served with a sandbox policy; a path outside the folder is not.
	c.chats[ch.ID] = ch
	m := http.NewServeMux()
	m.HandleFunc("GET /api/chats/{id}/run-file", c.handleChatRunFile)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/chats/chat_r/run-file?file="+runs[0].Files[0].File, nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("serve: %d %v", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/api/chats/chat_r/run-file?file=../chat_r.json", nil))
	if rec.Code != 404 {
		t.Fatalf("traversal: %d", rec.Code)
	}
}

func TestChatRunCodeLimits(t *testing.T) {
	c := chatController(t)
	// Off: no runner. On with no exec node: the answer goes ahead with a note.
	if c.newCodeRunner(&Chat{ID: "x", dir: c.chatsDir()}, nil) != nil {
		t.Fatal("runner for a chat with run code off")
	}
	run := c.newCodeRunner(&Chat{ID: "y", RunCode: true, dir: c.chatsDir()}, nil)
	_, note, ran, err := c.answerWithRun(context.Background(), nil, "qwen3-8b", hist("q"), 8192, 1024, run)
	if ran || err != nil || !strings.Contains(note, "no online node") {
		t.Fatalf("no exec node: ran=%v note=%q err=%v", ran, note, err)
	}
	run.stub = func(lang, code string) (*ExecOutput, map[string][]byte, error) {
		return &ExecOutput{ExitCode: 1, StderrTail: "boom"}, nil, nil
	}
	if _, note, ran, _ := c.answerWithRun(context.Background(), nil, "llama-3.2-1b", hist("q"), 8192, 1024, run); ran || !strings.Contains(note, "too small") {
		t.Fatalf("small model: ran=%v note=%q", ran, note)
	}
	if s := run.run(context.Background(), `{"language":"cobol","code":"x"}`); !strings.Contains(s, "must be one of") {
		t.Fatal(s)
	}
	if s := run.run(context.Background(), `{"language":"bash","code":"exit 1"}`); !strings.Contains(s, "No node") {
		t.Fatal(s) // sh is not offered by the stub
	}
	for i := 0; i < maxRunsPerTurn; i++ {
		if s := run.run(context.Background(), `{"language":"python3","code":"raise SystemExit(1)"}`); i == 0 && !strings.Contains(s, "Exit code 1") {
			t.Fatal(s)
		}
	}
	if s := run.run(context.Background(), `{"language":"python","code":"1"}`); !strings.Contains(s, "at most") {
		t.Fatal(s)
	}
}

// The chat's documents go along as files/ inputs.
func TestChatRunCodeDocs(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_d", RunCode: true, dir: c.chatsDir()}
	ch.mu.Lock()
	ch.Messages = []ChatMsg{{ID: "m1", Role: "user", Text: "x", Docs: ch.saveDocs("m1", []chatDoc{{DocInfo{Name: "sales data.csv", Kind: "csv"}, "a\tb\n1\t2\n", []byte("a,b\n1,2\n")}, {DocInfo{Name: "spec.pdf", Kind: "pdf"}, "[page 1]\nhello", []byte("%PDF-1.4 x")}, {DocInfo{Name: "old.docx", Kind: "docx"}, "words", nil}})}}
	ch.mu.Unlock()
	run := c.newCodeRunner(ch, nil)
	// The uploaded files go as they are (a CSV keeps its commas), Office and PDF files also as text, and a file
	// whose original was not kept (an older chat) goes as text only.
	if got := strings.Join(run.names, " "); got != "files/sales_data.csv files/spec.pdf files/spec.pdf.txt files/old.docx.txt" || len(run.inputs) != 4 {
		t.Fatalf("names=%v inputs=%d", run.names, len(run.inputs))
	}
	if ch.docOrig(ch.Messages[0].Docs[0]) == nil || string(ch.docOrig(ch.Messages[0].Docs[0])) != "a,b\n1,2\n" {
		t.Fatal("the CSV was not kept as uploaded")
	}
	run.stub = func(string, string) (*ExecOutput, map[string][]byte, error) { return &ExecOutput{}, nil, nil }
	if tool, _ := run.tool(); !strings.Contains(tool.Description, "files/sales_data.csv") {
		t.Fatal(tool.Description)
	}
}

// Run code is on in new chats. Web search by a cloud model (the brief asked before the answer) must
// still happen then: before this was fixed, an answer on the run path never asked for it.
func TestCloudSearchBriefWithRunCodeOn(t *testing.T) {
	var searches int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "private stash passage") {
			t.Errorf("the stash passages were sent to the cloud search: %s", b)
		}
		searches++
		w.Write([]byte(`{"content":[{"type":"text","text":"llama.cpp b9999 came out today (https://example.com/rel)."}],"usage":{"input_tokens":10,"output_tokens":10}}`))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	for _, runOn := range []bool{true, false} {
		searches = 0
		c := chatController(t)
		enc, err := c.encrypt("k")
		if err != nil {
			t.Fatal(err)
		}
		c.settings.AnthropicKeyEnc, c.settings.ChatWebSearch, c.settings.ClaudeModel = enc, true, "claude-sonnet-5-5"
		ch := &Chat{ID: "chat_s", RunCode: runOn, dir: c.chatsDir(), Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "what is the newest llama.cpp build?"}}}
		c.chats[ch.ID] = ch
		run := c.newCodeRunner(ch, nil)
		if runOn {
			run.stub = func(string, string) (*ExecOutput, map[string][]byte, error) { return &ExecOutput{}, nil, nil }
		}
		var seen []InferenceSpec
		infer := scriptedInfer([]*InferenceOutput{{Text: "b9999."}}, nil, &seen)
		out, note, err := c.chatAnswer(context.Background(), ch.ID, infer, "qwen3-8b", hist("what is the newest llama.cpp build?"), "private stash passage", 8192, 1024, run, nil, nil)
		if err != nil || out == nil || out.Text != "b9999." {
			t.Fatalf("run=%v: out=%+v err=%v", runOn, out, err)
		}
		if searches != 1 {
			t.Fatalf("run=%v: %d cloud searches, want exactly 1", runOn, searches)
		}
		last := seen[0].Messages[len(seen[0].Messages)-1].Content
		if !strings.Contains(last, "b9999 came out today") || !strings.Contains(last, "private stash passage") || !strings.Contains(last, "newest llama.cpp build") {
			t.Fatalf("run=%v: the model's request lacks the search brief, the stash passage or the question: %q", runOn, last)
		}
		if !strings.Contains(note, "Searched the web") {
			t.Fatalf("run=%v: note = %q", runOn, note)
		}
	}
}

// A run summary the model copied into its answer is taken out (the real one is only in the history).
func TestStripFakeRunSummary(t *testing.T) {
	for in, want := range map[string]string{
		"Done.\n\n[Code run for this answer:\n- python on n1: exit 0, output: NET 200]":           "Done.",
		"[Code run for this answer:\n- python on n1: exit 0, output: [1, 2]]\nIt printed [1, 2].": "It printed [1, 2].",
		"No block here [x]": "No block here [x]",
		"A\n[Code run for this answer:\n- python on n1: exit 0]\nB\n[Code run for this answer:\n- go: x]": "A\n\nB",
		"[Code run for this answer:\n- python on n1: exit 0, output: [1]\n- go on n1: exit 0]\nok":        "ok",
		"[Code run for this answer:\n- python on n1: exit 0, output: 42] So it is 42.":                    "[Code run for this answer:\n- python on n1: exit 0, output: 42] So it is 42.",
		"The header is [Code run for this answer: and then\nx = [1]\nmore":                                "The header is [Code run for this answer: and then\nx = [1]\nmore",
		"[Code run for this answer:\n- python on n1: exit 0]":                                             "[Code run for this answer:\n- python on n1: exit 0]",
	} {
		if got := stripFakeRunSummary(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// A model that copies an earlier run summary instead of calling run_code is asked once to really run it.
func TestChatRunCodeFakeSummary(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_f", RunCode: true, dir: c.chatsDir(), Messages: []ChatMsg{{ID: "m1", Role: "user", Text: "again"}}}
	run := c.newCodeRunner(ch, nil)
	runs := 0
	run.stub = func(string, string) (*ExecOutput, map[string][]byte, error) {
		runs++
		return &ExecOutput{StdoutTail: "NET 200\n"}, nil, nil
	}
	var seen []InferenceSpec
	infer := scriptedInfer([]*InferenceOutput{
		{Text: "[Code run for this answer:\n- python on n1: exit 0, output: NONET]\nIt printed NONET."},
		{ToolCalls: []WireToolCall{toolCallOf("c1", "run_code", `{"language":"python","code":"print(1)"}`)}},
		{Text: "It printed NET 200."},
	}, nil, &seen)
	out, _, ran, err := c.answerWithRun(context.Background(), infer, "qwen3-8b", hist("again"), 8192, 1024, run)
	if err != nil || !ran || runs != 1 || out.Text != "It printed NET 200." {
		t.Fatalf("out=%+v ran=%v runs=%d err=%v", out, ran, runs, err)
	}
	if !strings.Contains(seen[1].Messages[len(seen[1].Messages)-1].Content, "nothing ran") {
		t.Fatal("the model was not told that nothing ran")
	}
	// Asked only once: a second copy is answered, without the block.
	runs, seen = 0, nil
	infer = scriptedInfer([]*InferenceOutput{
		{Text: "[Code run for this answer:\n- python on n1: exit 0]\nDone."},
		{Text: "[Code run for this answer:\n- python on n1: exit 0]\nDone."},
	}, nil, &seen)
	out, _, _, _ = c.answerWithRun(context.Background(), infer, "qwen3-8b", hist("again"), 8192, 1024, run)
	if runs != 0 || len(seen) != 2 || out.Text != "Done." {
		t.Fatalf("out=%+v seen=%d", out, len(seen))
	}
}
