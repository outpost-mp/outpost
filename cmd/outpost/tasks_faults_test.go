package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCommandToApproveHidesNothing(t *testing.T) {
	if got := commandToApprove(" ls\nrm -r data\n"); got != "ls\nrm -r data" {
		t.Errorf("%q", got)
	}
	if got := commandToApprove("rm -r data\rls \u202e"); got != "rm -r data[U+000D]ls [U+202E]" {
		t.Errorf("%q", got)
	}
	got := commandToApprove("START" + strings.Repeat("é", 9000) + "END")
	if !strings.HasPrefix(got, "START") || !strings.HasSuffix(got, "END") || !strings.Contains(got, "characters in the middle are not shown") || !utf8.ValidString(got) {
		t.Errorf("%.80q … %.80q", got, got[len(got)-80:])
	}
	if got := commandLine("ls\nrm x\npwd", 100); got != "ls (and 2 more lines)" {
		t.Errorf("%q", got)
	}
}

func TestLocalURL(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:8000/x": true, "http://localhost": true, "http://LOCALHOST:3000": true,
		"http://127.0.0.1.example.com": false, "http://localhost.example.com:80/": false, "http://127.0.0.1@example.com": false,
		"https://localhost": false, "file:///etc/passwd": false, "": false,
	} {
		if localURL(u) != want {
			t.Errorf("%s: want %v", u, want)
		}
	}
}

// A path that now leads out of the project stops the undo before it changes anything, and the originals stay.
func TestUndoKeepsOriginalsItCannotPutBack(t *testing.T) {
	tk := agentTask(t, map[string]string{"a.py": "one", "sub/b.py": "one"})
	for _, f := range []string{"a.py", "sub/b.py"} {
		if err := tk.writeFile(f, "two"); err != nil {
			t.Fatal(err)
		}
	}
	sub := filepath.Join(tk.repoDir(), "sub")
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), sub); err != nil {
		t.Skip("no links here:", err)
	}
	if n, err := tk.undoRound(1); err == nil || n != 0 {
		t.Fatalf("undid %d, %v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(tk.repoDir(), "a.py")); string(b) != "two" {
		t.Errorf("half undone: %s", b)
	}
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}
	if n, err := tk.undoRound(1); err != nil || n != 2 {
		t.Fatalf("undid %d, %v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(sub, "b.py")); string(b) != "one" {
		t.Errorf("not put back: %q", b)
	}
}

func TestLongAttachmentDoesNotPushOutShortOnes(t *testing.T) {
	tk := agentTask(t, nil)
	dir := filepath.Join(tk.dir, "attachments")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"long.txt": strings.Repeat("x", 5000), "short.txt": "the short one"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tk.Attachments = []Attachment{{Name: "long.txt", Kind: "text"}, {Name: "short.txt", Kind: "text"}}
	if got := attachmentContext(tk, 1000); !strings.Contains(got, "left out") || !strings.Contains(got, "the short one") {
		t.Errorf("%.300s", got)
	}
}

func TestSmallPlannerHasRoomAndCutsKeepLetters(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"n": {LoadPrefs: &ModelLoad{Ctx: 4096}}}}
	if b := c.plannerBudget(&Task{Planner: "node:n"}); b != 6144 {
		t.Errorf("budget %d", b)
	}
	c.nodes["n"].LoadPrefs.Ctx = 16384
	if b := c.plannerBudget(&Task{Planner: "node:n"}); b != (16384-4096)*3 {
		t.Errorf("budget %d", b)
	}
	if got := firstLine("aéé", 2); got != "a…" {
		t.Errorf("%q", got)
	}
}
