package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Files of earlier answers: only what lies in the chat's own folder, the newest of each, within the room.
func TestEarlierFilesAreChosenSafely(t *testing.T) {
	msgs := []ChatMsg{{ID: "m1", Role: "assistant", Text: "done", Runs: []CodeRun{{ID: "r1", Files: []RunFile{
		{Name: "never-kept.txt"}, {Name: "up.txt", File: `..\secret.txt`}, {Name: ".profile", File: "r1-profile"},
		{Name: "a.txt", File: "r1-a.txt"}, {Name: "b.txt", File: "r1-b.txt"}, {Name: "a.txt", File: "r1-a2.txt"}}}}}}
	var ch *Chat
	r, _ := filesRunner(t, msgs, func(c *Chat) {
		ch = c
		for name, text := range map[string]string{"r1-profile": "x", "r1-a.txt": "old", "r1-b.txt": "bbbb", "r1-a2.txt": "newer"} {
			if err := os.WriteFile(filepath.Join(c.runsDir(), name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	var names []string
	for _, s := range r.sources {
		names = append(names, s.name)
	}
	if !slices.Equal(names, []string{runFileName(".profile"), "a.txt", "b.txt", "a.txt"}) {
		t.Errorf("sources: %q", names)
	}
	for room, want := range map[int]string{9: "a.txt=newer b.txt=bbbb", 8: "a.txt=newer", 5: "a.txt=newer", 4: "b.txt=bbbb"} {
		f := chatFiles{sources: r.sources, room: room}
		f.loadMade()
		var got []string
		for _, n := range []string{"a.txt", "b.txt"} {
			if b, ok := f.made[n]; ok {
				got = append(got, n+"="+string(b))
			}
		}
		if strings.Join(got, " ") != want || len(f.made) != len(got) {
			t.Errorf("room for %d bytes: %q, want %q", room, f.made, want)
		}
	}
	// Read once: a file that changes on disk afterwards does not change under a running answer.
	f := chatFiles{sources: r.sources, room: 100}
	f.loadMade()
	if err := os.WriteFile(filepath.Join(ch.runsDir(), "r1-b.txt"), []byte("later"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f.loadMade(); string(f.made["b.txt"]) != "bbbb" {
		t.Errorf("read again: %q", f.made["b.txt"])
	}
	many := chatFiles{room: 1 << 20}
	for i := range maxRunFiles + 5 {
		many.sources = append(many.sources, &runSource{name: fmt.Sprintf("%d.txt", i), made: true, load: func() []byte { return []byte("x") }})
	}
	if many.loadMade(); len(many.made) != maxRunFiles || many.made[fmt.Sprintf("%d.txt", maxRunFiles+4)] == nil {
		t.Errorf("%d files", len(many.made))
	}
}

func TestDocumentIsMatchedWithTheOneItCameFrom(t *testing.T) {
	csv := func(rows ...string) []byte { return []byte(strings.Join(rows, "\n") + "\n") }
	reads := map[string]int{}
	src := func(name string, data []byte) *runSource {
		return &runSource{name: name, load: func() []byte { reads[name]++; return data }}
	}
	now, ok := readDocContent("new.csv", csv("apple,1", "birch,2", "cedar,3", "dune,4"))
	if !ok {
		t.Fatal("not read")
	}
	half := src("half.csv", csv("apple,1", "birch,2", "xerox,7", "yucca,8"))
	most := src("most.csv", csv("apple,1", "birch,2", "cedar,3", "yucca,8"))
	short := src("short.csv", csv("apple,1", "birch,2"))
	gone := src("gone.csv", nil)
	for what, c := range map[string]struct {
		sources []*runSource
		want    *runSource
	}{
		"the closest one, not the newest": {[]*runSource{most, half}, most},
		"half is not enough":              {[]*runSource{half}, nil},
		"two lines say too little":        {[]*runSource{short}, nil},
		"a file that is gone":             {[]*runSource{most, gone}, most},
		"another kind of file":            {[]*runSource{src("notes.docx", csv("apple,1", "birch,2", "cedar,3")), src("notes.txt", nil)}, nil},
	} {
		f := chatFiles{sources: c.sources}
		if got := f.sourceOf("new.csv", now); got != c.want {
			t.Errorf("%s: %+v", what, got)
		}
	}
	f := chatFiles{sources: []*runSource{most, half}}
	f.sourceOf("new.csv", now)
	if reads["most.csv"] != 1 {
		t.Errorf("read %d times", reads["most.csv"])
	}
	if got := f.sourceOf("HALF.csv", now); got != half {
		t.Errorf("the same name in capitals: %+v", got)
	}
	// Only the six newest are looked through.
	f.sources = []*runSource{most}
	for i := range 5 {
		f.sources = append(f.sources, src(fmt.Sprintf("other%d.csv", i), csv("k,1", "l,2", "m,3")))
	}
	if f.sourceOf("new.csv", now) != most {
		t.Error("the sixth newest was not looked at")
	}
	f.sources = append(f.sources, src("other5.csv", csv("k,1", "l,2", "m,3")))
	if f.sourceOf("new.csv", now) != nil {
		t.Error("the seventh newest was read")
	}
}

func TestOldFileIsNotHandedOutAgain(t *testing.T) {
	r := &codeRunner{carry: map[string][]byte{}}
	r.sources = []*runSource{{name: "a.txt", made: true, load: func() []byte { return []byte("old") }}}
	r.room = 100
	run := &CodeRun{Code: "print(1)"}
	if !r.untouched(run, "a.txt", []byte("old")) {
		t.Error("an old file counts as this answer's")
	}
	if r.untouched(run, "a.txt", []byte("new")) || r.untouched(run, "b.txt", []byte("old")) || r.untouched(&CodeRun{Code: "open('a.txt')"}, "a.txt", []byte("old")) {
		t.Error("a file of this answer was taken for an old one")
	}
	r.carry["a.txt"] = []byte("old") // written by an earlier run of this very answer
	if r.untouched(run, "a.txt", []byte("old")) {
		t.Error("a file this answer wrote was taken for an old one")
	}
}

func TestWhenAnAnswerRepeatsAnOldRun(t *testing.T) {
	runs := func(out ...string) *codeRunner {
		r := &codeRunner{}
		for i, o := range out {
			r.prior = append(r.prior, CodeRun{ID: fmt.Sprint(i), Stdout: o, Lang: "python", Code: "print('" + o + "')"})
		}
		return r
	}
	for _, c := range []struct {
		answer string
		runs   *codeRunner
		want   string
	}{
		{"alpha beta only", runs("alpha beta gamma delta"), "0"}, // half of the words
		{"alpha only", runs("alpha beta gamma"), ""},             // a third
		{"alpha beta", runs("alpha alpha alpha beta gamma delta"), "0"},
		{"alpha", runs("alpha alpha alpha beta gamma"), ""}, // the same word three times is one word
		{"alpha", runs("alpha", "alpha"), "1"},              // the newest
		{"alpha", runs("alpha", "x", "y"), "0"},
		{"alpha", runs("alpha", "x", "y", "z"), ""}, // too long ago
		{"alpha", runs(""), ""},
		{"alpha", runs(), ""},
	} {
		got := ""
		if old := c.runs.repeatsOldRun(c.answer); old != nil {
			got = old.ID
		}
		if got != c.want {
			t.Errorf("%q: run %q, want %q", c.answer, got, c.want)
		}
	}

	spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "again"}}, Params: InferenceParams{MaxTokens: 5000}}
	r := runs("alpha beta")
	var asked []InferenceSpec
	replies := []string{}
	fail := -1
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		asked = append(asked, s)
		if len(asked)-1 == fail {
			return nil, errors.New("the node went away")
		}
		return &InferenceOutput{Text: replies[len(asked)-1]}, nil
	}
	for fail = range 3 {
		asked, replies = nil, []string{"A", "B", ""}
		if out, err := r.askRunAgain(t.Context(), infer, spec, "alpha beta"); err == nil || out != nil || len(asked) != fail+1 {
			t.Errorf("a fault in question %d: %+v %v after %d questions", fail+1, out, err, len(asked))
		}
	}
	fail = -1
	asked = nil
	if out, err := r.askRunAgain(t.Context(), infer, spec, "alpha beta"); out != nil || err != nil || len(asked) != 3 {
		t.Fatalf("%+v %v", out, err)
	}
	if n := asked[2].Params.MaxTokens; n != 600+len(r.prior[0].Code)*2/3 {
		t.Errorf("%d tokens for the changed program", n)
	}
	var said []string
	for _, m := range asked[2].Messages {
		said = append(said, m.Role+":"+strings.SplitN(m.Content, "\n", 2)[0])
	}
	if len(said) != 8 || said[2] != "assistant:alpha beta" || said[4] != "assistant:A" || said[6] != "assistant:B" || !strings.HasPrefix(said[7], "user:Then call run_code") {
		t.Errorf("the conversation it sees: %q", said)
	}
	// After a tool result it had what it needed.
	asked = nil
	spec.Messages = append(spec.Messages, ChatMessage{Role: "tool", Content: "result"})
	if out, err := r.askRunAgain(t.Context(), infer, spec, "alpha beta"); out != nil || err != nil || len(asked) != 0 {
		t.Errorf("%+v %v, asked %d times", out, err, len(asked))
	}
}
