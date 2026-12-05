package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTextToolCalls(t *testing.T) {
	c, rest := textToolCalls("[read_file] [path:README.md] [/read_file]", projectReadTools)
	if len(c) != 1 || c[0].Name != "read_file" || !strings.Contains(c[0].Args, `"path":"README.md"`) || rest != "" {
		t.Fatalf("bracket: %+v %q", c, rest)
	}
	c, _ = textToolCalls(`<tool_call>{"name":"search","arguments":{"pattern":"foo"}}</tool_call>`, projectReadTools)
	if len(c) != 1 || c[0].Name != "search" {
		t.Fatalf("tag: %+v", c)
	}
	// A thread read written the way qwen3-coder does it: the name as plain text between the tags.
	tools := append(append([]agentTool(nil), projectReadTools...), threadReadTool)
	c, rest = textToolCalls("[read_thread] Thread: Compare the two config parsers (chat_d4e5f6) [/read_thread]\n[read_thread]Review the README[/read_thread]", tools)
	if len(c) != 2 || c[0].Name != "read_thread" || !strings.Contains(c[0].Args, `"thread":"Compare the two config parsers (chat_d4e5f6)"`) || !strings.Contains(c[1].Args, `"thread":"Review the README"`) || rest != "" {
		t.Fatalf("plain thread read: %+v %q", c, rest)
	}
	if c, _ := textToolCalls("[read_thread] Thread: x [/read_thread]", projectReadTools); len(c) != 0 {
		t.Fatalf("read_thread parsed without the tool: %+v", c)
	}
	if c, _ := textToolCalls("see [1] and [note] here", projectReadTools); len(c) != 0 {
		t.Fatalf("plain brackets parsed: %+v", c)
	}
}

func TestProjectToolLoopRunsTextCall(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello readme"), 0o644)
	pr := newProjectReads(dir)
	n := 0
	step := func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		n++
		if n == 1 {
			return &llmResponse{Text: "[read_file] [path:README.md] [/read_file]"}, nil
		}
		last := req.Msgs[len(req.Msgs)-1].Text
		if !strings.Contains(last, "hello readme") {
			t.Errorf("tool result not fed back: %q", last)
		}
		return &llmResponse{Text: "It says hello."}, nil
	}
	resp, err := projectToolLoop(context.Background(), step, "sys", "q", 100, 1000, 10000, pr, nil)
	if err != nil || resp.Text != "It says hello." || len(pr.Notes) != 1 {
		t.Fatalf("%v %+v %v", err, resp, pr.Notes)
	}
}
