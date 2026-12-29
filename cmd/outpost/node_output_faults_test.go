package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A project's own script, such as ./build.sh, is looked for in the job's folder, where it runs.
func TestCommandInTheJobFolder(t *testing.T) {
	n := workNode(t)
	run := func(argv ...string) JobResult {
		t.Helper()
		n.mail.welcomed(true)
		n.mail.mu.Lock()
		n.mail.items = nil
		n.mail.mu.Unlock()
		spec, _ := json.Marshal(ExecSpec{Argv: argv})
		n.runJob(JobDispatch{JobID: "j", WorkspaceID: "ws_p", Kind: "exec", TimeoutS: 30, Spec: spec})
		return sentResult(t, n)
	}
	dir := n.wsDir("ws_p")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{"build.sh": 0o755, "sub/run.sh": 0o755, "plain.sh": 0o644} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho built\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, mode := range []string{sandboxOff, sandboxBasic} {
		n.sandbox = mode
		for _, argv := range []string{"./build.sh", "sub/run.sh"} {
			r := run(argv)
			var out ExecOutput
			json.Unmarshal(r.Output, &out)
			if r.Status != "succeeded" || out.ExitCode != 0 || !strings.Contains(out.StdoutTail, "built") {
				t.Errorf("%s, sandbox %s: %s %v %+v", argv, mode, r.Status, r.Error, out)
			}
		}
	}
	for argv, want := range map[string]string{"./plain.sh": "not marked as a program", "./none.sh": "not in the job's folder", "no-such-tool-here": "not installed on this node"} {
		if r := run(argv); r.Error == nil || r.Error.Code != "exec_not_found" || !strings.Contains(r.Error.Message, want) {
			t.Errorf("%s: %s %v", argv, r.Status, r.Error)
		}
	}
}

// Output on stdout and stderr by turns: a character that is only half there waits for its other half.
func TestLiveOutputKeepsCharactersWhole(t *testing.T) {
	n, got := listeningNode(t)
	s := newStreamer(n, "j", true)
	out, errw := s.writer("stdout"), s.writer("stderr")
	word := "é日😀"
	for i := range len(word) {
		out.Write([]byte(word[i : i+1]))
		errw.Write([]byte(word[i : i+1]))
	}
	out.Write([]byte("x\xe6")) // ends in the middle of one: sent as it is, at the end
	errw.Write([]byte("y"))
	s.close()
	n.send("end", nil)
	text := map[string]string{}
	for env := range got {
		if env.Type == "end" {
			break
		}
		var o JobOutput
		json.Unmarshal(env.Body, &o)
		text[o.Stream] += o.Data
	}
	if text["stdout"] != word+"x\uFFFD" || text["stderr"] != word+"y" {
		t.Errorf("%q", text)
	}
}

// An answer that is stopped at the thinking limit has used tokens too, though the server's own count never comes.
func TestThinkLimitCountsItsTokens(t *testing.T) {
	think := `{"choices":[{"delta":{"reasoning_content":"hm "}}]}`
	out, e, _, _, _ := readStream(t, chatStreamOpts{thinkBudget: 2}, `{"choices":[],"prompt_progress":{"total":900,"cache":100,"processed":900}}`, think, think, think, think)
	if e != nil || out.FinishReason != "think_limit" || out.OutputTokens != 3 || out.PromptTokens != 900 || out.CachedTokens != 100 {
		t.Errorf("%+v %v", out, e)
	}
}
