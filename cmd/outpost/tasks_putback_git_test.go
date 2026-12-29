package main

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// gitRounds is a task of a project linked to git whose requests the tests play by hand.
type gitRounds struct {
	*testing.T
	c          *Controller
	p          *Project
	tk         *Task
	bare, seed string
	branch     string
}

// newGitRounds: own is a project where each task has a branch and files of its own.
func newGitRounds(t *testing.T, own bool, guide string) *gitRounds {
	t.Helper()
	c := testController(t)
	p, bare, seed := treeProject(t, c)
	commitTo(t, seed, "dev", "guide.md", guide)
	p.GitTasks = own
	g := &gitRounds{t, c, p, treeTask(t, c, p, "task_aaaaaa", "Work on the guide"), bare, seed, p.GitBranch}
	if own {
		g.branch = g.tk.GitBranch
	} else {
		g.tk.GitBranch, g.tk.GitBase, g.tk.repo = "", "", p.repoDir()
		// Outpost's own git, which leaves line ends alone on Windows too.
		if _, err := c.git(context.Background(), p, p.repoDir(), "pull", "-q", "--ff-only", "origin", "dev"); err != nil {
			t.Fatal(err)
		}
	}
	g.tk.Plan = &Plan{}
	prepare(t, c, g.tk)
	return g
}

func (g *gitRounds) finish() {
	g.Helper()
	g.c.noteLosses(g.tk)
	g.tk.mu.Lock()
	g.tk.Status = "done"
	g.tk.mu.Unlock()
	g.c.exportRound(g.tk, g.p)
}

// round plays request n, which writes the files (name, text, name, text...).
func (g *gitRounds) round(n int, files ...string) {
	g.Helper()
	g.tk.nextRound(n)
	prepare(g.T, g.c, g.tk)
	for i := 0; i < len(files); i += 2 {
		if err := g.tk.writeFile(files[i], files[i+1]); err != nil {
			g.Fatal(err)
		}
	}
	g.finish()
}

func (g *gitRounds) post(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/tasks/"+g.tk.ID+path, strings.NewReader(body))
	r.SetPathValue("id", g.tk.ID)
	w := httptest.NewRecorder()
	switch {
	case strings.HasPrefix(path, "/undo"):
		g.c.handleUndoRound(w, r)
	case path == "/rewind":
		g.c.handleRewind(w, r)
	default:
		g.c.handleSaveTaskFile(w, r)
	}
	return w
}

func (g *gitRounds) held() bool {
	g.tk.mu.Lock()
	defer g.tk.mu.Unlock()
	return g.tk.Held
}

func (g *gitRounds) file(name string) string {
	return readAt(g.T, filepath.Join(g.tk.repoDir(), name))
}
func (g *gitRounds) pushed(name string) string {
	return gitT(g.T, g.bare, "show", g.branch+":"+name)
}

// Undoing a request that added a lot takes a lot away, and that is what the person asked for.
func TestUndoOfAGrownFileIsNoLoss(t *testing.T) {
	for _, own := range []bool{true, false} {
		short := codeLines(0, 100)
		long := short + bigDoc()
		g := newGitRounds(t, own, short)
		g.round(1, "other.txt", "x")
		g.round(2, "guide.md", long)
		if w := g.post("/undo?round=2", ""); w.Code != 200 || g.file("guide.md") != short {
			t.Fatalf("own %v: undo %d %s", own, w.Code, w.Body)
		}
		if g.held() {
			t.Errorf("own %v: the undone file waits for a person: %s", own, lossText(g.tk.Losses))
		}
		g.round(3, "guide.md", short+"one more\n")
		if g.held() || !strings.HasSuffix(g.pushed("guide.md"), "one more") {
			t.Errorf("own %v: the request after an undo was held back\n%s", own, taskEvents(g.tk))
		}
		// Going back to a version that never was committed, because it had lost most of the file, is still held.
		g.round(4, "guide.md", long)
		g.round(5, "guide.md", "# Guide\nmade up\n")
		g.round(6, "guide.md", long)
		if w := g.post("/undo?round=6", ""); w.Code != 200 || !g.held() {
			t.Errorf("own %v: undo %d %s, held %v", own, w.Code, w.Body, g.held())
		}
	}
}

// A person cut the file by hand: the next request's result is compared with what they made of it.
func TestCutByHandIsNoLossOfTheNextRequest(t *testing.T) {
	g := newGitRounds(t, true, bigDoc())
	g.round(1, "other.txt", "x")
	short := codeLines(0, 100)
	if w := g.post("/file", `{"path":"guide.md","content":`+strconv.Quote(short)+`}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	g.round(3, "guide.md", short+"one more\n", "code.go", codeLines(200, 600))
	if g.held() || !strings.HasSuffix(g.pushed("guide.md"), "one more") {
		t.Errorf("held back: %s\n%s", lossText(g.tk.Losses), taskEvents(g.tk))
	}
	if w := g.post("/file", `{"path":"code.go","content":`+strconv.Quote(codeLines(200, 300))+`}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	g.round(5, "code.go", "gone\n")
	if !g.held() {
		t.Error("a file that a request emptied after the edit by hand was committed")
	}
}

// A rewind takes back a result that waited, so nothing waits any more.
func TestRewindOfAHeldResult(t *testing.T) {
	g := newGitRounds(t, true, bigDoc())
	g.round(1, "other.txt", "x")
	g.round(2, "guide.md", "# Guide\n")
	if !g.held() {
		t.Fatal("not held")
	}
	if w := g.post("/rewind", `{"round":1}`); w.Code != 200 || g.file("guide.md") != bigDoc() {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if g.held() || len(g.tk.Losses) > 0 {
		t.Errorf("still waits: %s", lossText(g.tk.Losses))
	}
}

// Putting a file back to before a request must not take out what others changed in it since and git merged in.
func TestPutBackKeepsWhatOthersPushed(t *testing.T) {
	lines := strings.Split(strings.TrimSuffix(codeLines(0, 100), "\n"), "\n")
	with := func(at map[int]string) string {
		l := append([]string(nil), lines...)
		for i, s := range at {
			l[i] = s
		}
		return strings.Join(l, "\n") + "\n"
	}
	for _, own := range []bool{true, false} {
		g := newGitRounds(t, own, with(nil))
		g.round(1, "guide.md", with(map[int]string{5: "ours"}), "mine.txt", "one")
		commitTo(t, g.seed, g.branch, "guide.md", with(map[int]string{5: "ours", 90: "theirs"}))
		commitTo(t, g.seed, g.branch, "theirs.txt", "theirs")
		g.round(2, "mine.txt", "two") // merges theirs in: before it, or when its push is refused
		if got := g.file("guide.md"); !strings.Contains(got, "theirs") || !strings.Contains(got, "ours") {
			t.Fatalf("own %v: not merged\n%s", own, taskEvents(g.tk))
		}
		// What only this task touched can be undone.
		if w := g.post("/undo?round=2", ""); w.Code != 200 || g.file("mine.txt") != "one" {
			t.Fatalf("own %v: undo of the second request: %d %s", own, w.Code, w.Body)
		}
		w := g.post("/undo?round=1", "")
		if got := g.file("guide.md"); !strings.Contains(got, "theirs") {
			t.Errorf("own %v: the undo took the others' line out (%d)", own, w.Code)
		} else if w.Code != 409 || !strings.Contains(w.Body.String(), "guide.md") || g.file("mine.txt") != "one" {
			t.Errorf("own %v: %d %s", own, w.Code, w.Body)
		}
		// A request that changed the file after the merge can be undone: its copy has their line.
		g.round(3, "guide.md", with(map[int]string{5: "ours again", 90: "theirs"}))
		if w := g.post("/undo?round=3", ""); w.Code != 200 || !strings.Contains(g.file("guide.md"), "theirs") {
			t.Errorf("own %v: undo of a later request: %d %s", own, w.Code, w.Body)
		}
	}
}

// The task's branch was merged into the base branch by hand and went forward to that: its commit is no longer on the
// first-parent line, and others' work after it still counts.
func TestPutBackAfterTheBranchWentForward(t *testing.T) {
	g := newGitRounds(t, true, codeLines(0, 100))
	g.round(1, "guide.md", "ours\n"+codeLines(0, 100), "mine.txt", "one")
	gitT(t, g.seed, "fetch", "-q", "origin")
	gitT(t, g.seed, "checkout", "-q", "-B", "other", "origin/dev")
	gitT(t, g.seed, "merge", "-q", "--no-ff", "-m", "merge it", "origin/"+g.branch)
	gitT(t, g.seed, "push", "-q", "origin", "other:dev")
	commitTo(t, g.seed, "dev", "guide.md", "ours\n"+codeLines(0, 100)+"theirs\n")
	g.round(2, "mine.txt", "two")
	if w := g.post("/undo?round=2", ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := g.post("/undo?round=1", ""); w.Code != 409 || !strings.Contains(g.file("guide.md"), "theirs") || !strings.Contains(w.Body.String(), "changed guide.md in") {
		t.Errorf("%d %s\n%s", w.Code, w.Body, taskEvents(g.tk))
	}
}

// The plan of the undone request meant to write the file anew; the next request's plan does not say so.
func TestUndoOfAFileWrittenAnew(t *testing.T) {
	short := codeLines(0, 100)
	g := newGitRounds(t, true, short)
	g.round(1, "other.txt", "x")
	g.tk.Plan = &Plan{Rewrite: []string{"guide.md"}}
	g.round(2, "guide.md", short+bigDoc())
	if w := g.post("/undo?round=2", ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	g.tk.Plan = &Plan{}
	g.round(3, "guide.md", short+"one more\n")
	if g.held() || !strings.HasSuffix(g.pushed("guide.md"), "one more") {
		t.Errorf("held back\n%s", taskEvents(g.tk))
	}
}

// Tasks that share a branch: what a stopped one wrote is committed with the round of another, and others' work comes in on
// top. Or another task changed the file later and is deleted by the time of the undo.
func TestPutBackOnASharedBranch(t *testing.T) {
	text := codeLines(0, 100)
	for _, deleted := range []bool{false, true} {
		g := newGitRounds(t, false, text)
		if err := g.tk.writeFile("guide.md", "ours\n"+text); err != nil { // not committed yet
			t.Fatal(err)
		}
		b := *g // the other task
		b.tk = gapTask(t, g.c, g.p, "task_bbbbbb", "", "done")
		b.tk.Plan, b.tk.repo = &Plan{}, g.p.repoDir()
		if deleted {
			g.finish()
			b.round(1, "guide.md", "ours\n"+text+"by the other task\n")
			g.c.deleteTaskNow(b.tk)
		} else {
			b.round(1, "b.txt", "b")
			commitTo(t, g.seed, g.branch, "guide.md", "ours\n"+text+"theirs\n")
			b.round(2, "b.txt", "b2")
			g.round(2, "mine.txt", "x")
		}
		now := g.file("guide.md")
		g.tk.mu.Lock()
		g.tk.Status = "done"
		g.tk.mu.Unlock()
		if _, err := g.c.putBack(g.tk, 0); err == nil || !strings.Contains(err.Error(), "guide.md") || g.file("guide.md") != now {
			t.Errorf("deleted %v: %v, the file has %q", deleted, err, g.file("guide.md")[len(g.file("guide.md"))-20:])
		}
	}
}

// A person merged the task's newest commit into a local one of theirs, as git pull does: only their own file is theirs.
func TestPutBackAfterAPullByOthers(t *testing.T) {
	g := newGitRounds(t, true, codeLines(0, 100))
	g.round(1, "guide.md", "one\n"+codeLines(0, 100))
	gitT(t, g.seed, "fetch", "-q", "origin")
	gitT(t, g.seed, "checkout", "-q", "-B", "other", "origin/"+g.branch)
	writeAt(t, filepath.Join(g.seed, "theirs.txt"), "theirs")
	gitT(t, g.seed, "add", "-A")
	gitT(t, g.seed, "commit", "-q", "-m", "local")
	g.round(2, "guide.md", "two\n"+codeLines(0, 100))
	gitT(t, g.seed, "fetch", "-q", "origin")
	gitT(t, g.seed, "merge", "-q", "-m", "pull", "origin/"+g.branch)
	gitT(t, g.seed, "push", "-q", "origin", "other:"+g.branch)
	g.round(3, "mine.txt", "x")
	if g.file("theirs.txt") != "theirs" {
		t.Fatal("not merged")
	}
	if n, err := g.c.putBack(g.tk, 0); err != nil || n == 0 || g.file("theirs.txt") != "theirs" || g.file("guide.md") != codeLines(0, 100) {
		t.Errorf("%d files, %v", n, err)
	}
}
