package main

import (
	"errors"
	"strings"
	"testing"
)

func TestWithBuildHint(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"n": {Hello: &Hello{Runtime: &RuntimeInfo{Build: "b12345"}}}}}
	plain := c.withBuildHint("n", "qwen3.5-4b-q4km", errors.New("boom"))
	if plain != "boom" {
		t.Errorf("an ordinary model keeps the plain error: %q", plain)
	}
	got := c.withBuildHint("n", "deepseek-v4.1-flash-1017-ud-iq1s", errors.New("boom"))
	if !strings.Contains(got, "boom") || !strings.Contains(got, "PR #30817") || !strings.Contains(got, "llama.cpp b12345") {
		t.Errorf("hint missing parts: %q", got)
	}
}
