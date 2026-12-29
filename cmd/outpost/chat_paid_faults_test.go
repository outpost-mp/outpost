package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A paid answer with nothing in it says why, and one that was cut says so.
func TestPaidEmptyAnswerSaysWhy(t *testing.T) {
	for _, tc := range []struct{ reply, stop, wantErr, wantNote string }{
		{`[]`, "max_tokens", "used up its whole answer limit", ""},
		{`[]`, "refusal", "refused to answer", ""},
		{`[]`, "end_turn", "it stopped with: end_turn", ""},
		{`[{"type":"text","text":"Half of"}]`, "max_tokens", "", "cut off"},
	} {
		c, p, pc, _ := projectWebRig(t, false, "!unused", "!unused")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"max_tokens":32000`) {
				t.Errorf("limit: %.200s", b)
			}
			io.WriteString(w, `{"content":`+tc.reply+`,"stop_reason":"`+tc.stop+`","usage":{"input_tokens":10,"output_tokens":2}}`)
		}))
		t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
		pc.pick = &cloudPick{"claude", "claude-opus-5-6"}
		msg := c.answerProjectChat(context.Background(), p, pc)
		srv.Close()
		if !strings.Contains(msg.Error, tc.wantErr) || (tc.wantErr == "") != (msg.Error == "") || !strings.Contains(msg.Note, tc.wantNote) {
			t.Errorf("%s: error %q, note %q", tc.stop, msg.Error, msg.Note)
		}
	}
}

// A name that several files share shows all of them and says so.
func TestNamedFilesSharedName(t *testing.T) {
	repo := t.TempDir()
	for _, f := range []string{"a/util.go", "b/util.go"} {
		os.MkdirAll(filepath.Join(repo, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(repo, f), []byte("package "+filepath.Dir(f)+"\n"), 0o600)
	}
	text, names := namedFiles(repo, "what is in util.go?", 10000)
	if len(names) != 2 || !strings.Contains(text, "Several files are named util.go") || !strings.Contains(text, "package a") || !strings.Contains(text, "package b") {
		t.Errorf("%v\n%s", names, text)
	}
	if _, names := namedFiles(repo, "look at b/util.go", 10000); len(names) != 1 || names[0] != "b/util.go" {
		t.Errorf("a full path: %v", names)
	}
}

// The advisor is given the files the answer's notes name.
func TestAnswerFiles(t *testing.T) {
	g := newChatRig(t)
	c := g.c
	testProjectIn(t, c, "proj_a", "Shed")
	p := c.getProject("proj_a")
	p.Owner = "uA"
	os.MkdirAll(p.repoDir(), 0o755)
	os.WriteFile(filepath.Join(p.repoDir(), "plan.md"), []byte("one\nTWO-PLANKS\nthree\n"), 0o600)
	got := c.answerFiles("uA", "proj_a", []string{"Read plan.md 2-2", "Read thread x", "Searched \"a\"", "Read gone.md"}, 4000)
	if !strings.Contains(got, "TWO-PLANKS") || strings.Contains(got, "three") || strings.Contains(got, "gone.md") {
		t.Errorf("%q", got)
	}
	if got := c.answerFiles("uA", "proj_a", []string{"Listed the project"}, 4000); got != "" {
		t.Errorf("nothing was read: %q", got)
	}
}
