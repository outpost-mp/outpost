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
