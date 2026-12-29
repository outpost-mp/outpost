package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func codeLines(from, to int) string {
	var b strings.Builder
	for i := from; i < to; i++ {
		fmt.Fprintf(&b, "\tresult%d := compute%d(input%d, %d)\n", i, i, i, i*3)
	}
	return b.String()
}

func cf(path, before, after string) changedFile {
	return changedFile{path: path, before: before, after: after}
}

// What counts as a loss, and what is ordinary work.
func TestLossesIn(t *testing.T) {
	old := codeLines(0, 200)
	for name, c := range map[string]struct {
		files []changedFile
		want  int
	}{
		"the fault":            {[]changedFile{cf("d.md", bigDoc(), strings.Repeat("Something made up.\n", 70))}, 1},
		"cut off":              {[]changedFile{cf("a.go", old, codeLines(0, 60))}, 1},
		"emptied":              {[]changedFile{cf("a.go", old, "")}, 1},
		"few long lines":       {[]changedFile{cf("a.md", strings.Repeat("one two three four five ", 300), "short")}, 1},
		"a picture":            {[]changedFile{cf("a.png", "\x89PNG\x00"+strings.Repeat("\x00\x01", 3000), "a picture of a cat")}, 1},
		"one line changed":     {[]changedFile{cf("a.go", old, strings.Replace(old, "compute7(", "other(", 1))}, 0},
		"a third removed":      {[]changedFile{cf("a.go", old, codeLines(0, 140))}, 0},
		"moved to a new file":  {[]changedFile{cf("a.go", old, codeLines(0, 50)), cf("b.go", "", codeLines(50, 200))}, 0},
		"indented anew":        {[]changedFile{cf("a.go", old, strings.ReplaceAll(old, "\t", "        "))}, 0},
		"renamed all over":     {[]changedFile{cf("a.go", old, strings.ReplaceAll(old, "input", "value"))}, 0},
		"a small file is new":  {[]changedFile{cf("a.go", codeLines(0, 20), "package a\n")}, 0},
		"a new file":           {[]changedFile{cf("a.go", "", old)}, 0},
		"too long to compare":  {[]changedFile{{path: "a.csv", was: 30 << 20, after: "a,b\n"}}, 1},
		"long, and still is":   {[]changedFile{{path: "a.csv", was: 9 << 20, after: strings.Repeat("a,b\n", 5<<18)}}, 0},
		"a new picture for it": {[]changedFile{cf("a.png", "\x89PNG\x00"+strings.Repeat("\x00\x01", 3000), "\x89PNG\x00")}, 0},
	} {
		if got := lossesIn(c.files); len(got) != c.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := lossText(lossesIn([]changedFile{cf("d.md", bigDoc(), "# x\n")})); got != "d.md lost 821 of its 821 lines" {
		t.Error(got)
	}
}

func commitHeld(c *Controller, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/tasks/"+id+"/commit", strings.NewReader(body))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	c.handleCommitHeld(w, r)
	return w
}

// A result that lost most of a file is not committed or pushed until a person says so.
func TestALossWaitsForAPerson(t *testing.T) {
	c := testController(t)
	p, bare, seed := treeProject(t, c)
	commitTo(t, seed, "dev", "guide.md", bigDoc())
	tk := treeTask(t, c, p, "task_aaaaaa", "Change one sentence")
	tk.Plan = &Plan{}
	prepare(t, c, tk)
	guide := filepath.Join(tk.repoDir(), "guide.md")
	pushed := func() string { return gitT(t, bare, "branch", "--list", tk.GitBranch) }
	held := func() bool {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		return tk.Held && tk.waitsHeldLocked()
	}
	round := func(text string) {
		t.Helper()
		if err := tk.writeFile("guide.md", text); err != nil {
			t.Fatal(err)
		}
		c.noteLosses(tk)
		tk.mu.Lock()
		tk.Status = "done"
		tk.mu.Unlock()
		c.exportRound(tk, p)
	}

	round("# Guide\nmade up\n")
	if !held() || pushed() != "" {
		t.Fatalf("held %v, pushed %q", held(), pushed())
	}
	if got := taskEvents(tk); !strings.Contains(got, "Not committed: guide.md lost 821 of its 821 lines") {
		t.Errorf("task says %s", got)
	}
	if s := tk.summaryLocked(); !s.NeedsYou {
		t.Error("the task does not say that it waits")
	}
	if got := resultText(tk); !strings.Contains(got, "guide.md lost 821 of its 821 lines") {
		t.Errorf("result: %s", got)
	}
	// Another request that leaves the file as it is does not get past it.
	tk.nextRound(2)
	if err := tk.writeFile("other.txt", "x"); err != nil {
		t.Fatal(err)
	}
	c.exportRound(tk, p)
	if !held() || pushed() != "" {
		t.Fatal("the next request committed it")
	}
	// Undoing that second request leaves the first one's loss waiting.
	und := httptest.NewRequest("POST", "/api/tasks/"+tk.ID+"/undo?round=2", nil)
	und.SetPathValue("id", tk.ID)
	w := httptest.NewRecorder()
	if c.handleUndoRound(w, und); w.Code != 200 || !held() {
		t.Fatalf("undo %d %s, held %v", w.Code, w.Body, held())
	}
	// A program connected over MCP cannot say yes.
	r := httptest.NewRequest("POST", "/api/tasks/"+tk.ID+"/commit", nil)
	r.SetPathValue("id", tk.ID)
	w = httptest.NewRecorder()
	if c.handleCommitHeld(w, r.WithContext(context.WithValue(r.Context(), mcpCallKey{}, true))); w.Code != 403 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// A yes to a version that is not there any more is no yes.
	if w := commitHeld(c, tk.ID, `{"seen":["0000"]}`); w.Code != 409 || pushed() != "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := tk.writeFile("guide.md", "# Guide\nmade up again\n"); err != nil {
		t.Fatal(err)
	}
	if w := commitHeld(c, tk.ID, ""); w.Code != 200 { // yes to what was shown, which has changed since
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	waitUntil(t, "the commit was tried", func() bool { return strings.Count(taskEvents(tk), "Not committed:") == 3 })
	if !held() || pushed() != "" {
		t.Fatal("a version nobody saw was committed")
	}
	waitUntil(t, "the project is free", func() bool { return commitHeld(c, tk.ID, "").Code == 200 })
	waitUntil(t, "the push", func() bool { return pushed() != "" })
	if got := gitT(t, bare, "show", tk.GitBranch+":guide.md"); !strings.Contains(got, "made up again") {
		t.Errorf("pushed %q", clipText(got, 200))
	}
	waitUntil(t, "nothing waits", func() bool { return !held() })
	waitUntil(t, "a second yes is refused", func() bool { return commitHeld(c, tk.ID, "").Code == 409 })
	waitUntil(t, "the commit's own work has ended", func() bool {
		release, err := c.holdProject(tk)
		if err == nil {
			release()
		}
		return err == nil
	})
	if textAt(guide) != "# Guide\nmade up again\n" {
		t.Error("the file changed")
	}
}

// What was asked for goes through: a rewrite and a deletion that the plan names. A plan that nobody saw may not say so itself.
func TestALossThatWasAskedFor(t *testing.T) {
	for name, tc := range map[string]struct {
		plan Plan
		self int
		want int
		ask  string
	}{
		"not asked":            {Plan{}, 0, 1, "Rewrite guide.md"},
		"asked":                {Plan{Rewrite: []string{"guide.md"}}, 0, 0, "Rewrite guide.md"},
		"the plan says so":     {Plan{Rewrite: []string{"guide.md"}}, 0, 1, "Fix a typo in guide.md"},
		"nobody saw the plan":  {Plan{Rewrite: []string{"guide.md"}}, 1, 1, "Rewrite guide.md"},
		"a schedule, unasked":  {Plan{Rewrite: []string{"guide.md"}}, 0, 1, "Tidy up the docs"},
		"a schedule that asks": {Plan{Rewrite: []string{"guide.md"}}, 0, 0, "Use today's numbers. Write Guide.md anew."},
	} {
		c := testController(t)
		tk := agentTask(t, map[string]string{"guide.md": bigDoc(), "old.md": bigDoc()})
		tk.Plan, tk.SelfStarted = &tc.plan, tc.self
		tk.Prompt, tk.Unattended = tc.ask, strings.HasPrefix(name, "a schedule")
		if err := tk.writeFile("guide.md", "# Guide\n"); err != nil {
			t.Fatal(err)
		}
		got, err := c.findLosses(context.Background(), tk)
		if err != nil || len(got) != tc.want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}
