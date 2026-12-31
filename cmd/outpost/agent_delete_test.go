package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func deleteCall(p string) toolCall {
	b, _ := json.Marshal(map[string]string{"path": p})
	return call("d", "delete_file", string(b))
}

func deleter(tk *Task, c *Controller) *agentRun {
	return c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolReadFile, toolWriteFile, toolDeleteFile})
}

func isThere(tk *Task, p string) bool {
	_, err := os.Lstat(filepath.Join(tk.repoDir(), filepath.FromSlash(p)))
	return err == nil
}

// What must not go stays, and the agent is told why.
func TestAgentDeleteRefuses(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.txt")
	os.WriteFile(outside, []byte("x"), 0o644)
	tk := agentTask(t, map[string]string{"a.txt": "a\n", "docs/b.md": "b\n", ".git/config": "x\n", ".outpostignore": "secret/\n", "secret/key": "k\n",
		"app_test.go": "package x\n", "test.sh": "x\n", "long.txt": bigFile(60)})
	c := testController(t)
	a := deleter(tk, c)
	a.keepTests = true
	cases := map[string]string{"": "path is required", ".": "folder", "..": "error: ", "docs": "folder", "docs/": "folder", "./docs": "folder", "../x": "error: ", "/etc/hosts": "error: ",
		outside: "error: ", "docs/../../x": "error: ", ".git/config": ".git", ".GIT/config": ".git", "docs/../.git/config": ".git", "secret/key": "error: ", ".outpostignore": "only a person",
		"docs/../.outpostignore": "only a person", "gone.txt": "no such file", "app_test.go": "is a test", "test.sh": "is a test", "long.txt": "have not read all"}
	if runtime.GOOS != "windows" {
		os.Symlink(outside, filepath.Join(tk.repoDir(), "out.txt"))
		os.Symlink(".git", filepath.Join(tk.repoDir(), "g"))
		os.Symlink("a.txt", filepath.Join(tk.repoDir(), "link.txt"))
		os.Symlink("docs", filepath.Join(tk.repoDir(), "d"))
		cases["d/b.md"] = "exact path"
		cases["out.txt"], cases["g/config"], cases["g"], cases["link.txt"] = "error: ", ".git", ".git", "not an ordinary file"
	}
	for p, want := range cases {
		if got := a.execute(context.Background(), deleteCall(p)); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", p, got, want)
		}
	}
	for _, p := range []string{"a.txt", "docs/b.md", ".git/config", ".outpostignore", "secret/key", "app_test.go", "test.sh", "long.txt"} {
		if !isThere(tk, p) {
			t.Errorf("%s is gone", p)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a file outside the project is gone")
	}
	if len(a.Written) != 0 || len(tk.roundManifestNow().Files) != 0 {
		t.Errorf("%v %v", a.Written, tk.roundManifestNow().Files)
	}
	b := c.newAgent(tk, "", "Look", "sys", "go", "", []agentTool{toolReadFile})
	if got := b.execute(context.Background(), deleteCall("a.txt")); !strings.Contains(got, "no such tool") {
		t.Errorf("an investigation deletes: %q", got)
	}
}

// A deleted file is a change of the round like any other: it counts, and Undo and a new try bring it back.
func TestAgentDeleteIsUndone(t *testing.T) {
	tk := agentTask(t, map[string]string{"docs/old.md": "old\n", "run.sh": "echo\n"})
	os.Chmod(filepath.Join(tk.repoDir(), "run.sh"), 0o755)
	a := deleter(tk, testController(t))
	do := func(tc toolCall, want string) {
		t.Helper()
		if got := a.execute(context.Background(), tc); !strings.HasPrefix(got, want) {
			t.Fatalf("%s: %q", tc.Args, got)
		}
	}
	do(call("w", "write_file", `{"path":"new.md","content":"n"}`), "wrote")
	do(deleteCall("new.md"), "deleted") // made and taken away again: nothing is left of it
	do(deleteCall("./docs/old.md"), "deleted")
	do(deleteCall("run.sh"), "deleted")
	if isThere(tk, "docs") || isThere(tk, "run.sh") || isThere(tk, "new.md") || !slices.Contains(a.Written, "docs/old.md") || len(tk.Touched) != 0 {
		t.Fatalf("%v %v", a.Written, tk.Touched)
	}
	if got := tk.roundManifestNow().Files; len(got) != 2 || got["docs/old.md"] != "deleted" {
		t.Fatalf("%v", got)
	}
	do(call("r", "read_file", `{"path":"docs/old.md"}`), "(this change deleted the file")
	if _, err := tk.putFiles(0); err != nil || !isThere(tk, "docs/old.md") || !isThere(tk, "run.sh") {
		t.Fatalf("a new try: %v", err)
	}
	do(deleteCall("docs/old.md"), "deleted")
	if _, err := tk.undoRound(1); err != nil || !isThere(tk, "docs/old.md") {
		t.Fatalf("undo: %v", err)
	}
	if st, err := os.Stat(filepath.Join(tk.repoDir(), "run.sh")); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o755 {
		t.Errorf("run.sh: %v %v", st, err)
	}
}

// A long file that was there before goes only when its text is elsewhere or a person has looked.
func TestAgentDeleteOfALongFile(t *testing.T) {
	text := ""
	for i := range 60 {
		text += "the line number " + strings.Repeat("x", i) + " of it\n"
	}
	for _, tc := range []struct {
		name          string
		alone, moved  bool
		gone, waiting bool
	}{
		{name: "somebody is there", gone: true, waiting: true},
		{name: "nobody is there", alone: true},
		{name: "nobody is there and it was moved", alone: true, moved: true, gone: true},
	} {
		tk := agentTask(t, map[string]string{"long.txt": text})
		tk.Unattended = tc.alone
		c := testController(t)
		a := deleter(tk, c)
		a.execute(context.Background(), call("r", "read_file", `{"path":"long.txt"}`))
		if tc.moved {
			if err := tk.writeFile("kept.txt", text); err != nil {
				t.Fatal(err)
			}
		}
		got := a.execute(context.Background(), deleteCall("long.txt"))
		losses, err := c.findLosses(context.Background(), tk)
		if err != nil || isThere(tk, "long.txt") == tc.gone || (len(losses) == 1) != tc.waiting {
			t.Errorf("%s: %q, %v, %v", tc.name, got, losses, err)
		}
		if tc.moved { // where it went to stays while nobody is there, and when it goes the text is lost
			a.noteSeen("kept.txt", text)
			if got := a.execute(context.Background(), deleteCall("kept.txt")); !strings.HasPrefix(got, "error: ") || !isThere(tk, "kept.txt") {
				t.Errorf("%s: the copy: %q", tc.name, got)
			}
			tk.Unattended = false
			a.execute(context.Background(), deleteCall("kept.txt"))
			if losses, _ := c.findLosses(context.Background(), tk); len(losses) != 1 {
				t.Errorf("%s: moved and lost: %v", tc.name, losses)
			}
		}
		if tc.waiting { // a yes to this deletion is not one to the next
			tk.acceptedLocked("long.txt", contentSum(""))
			if losses, _ := c.findLosses(context.Background(), tk); len(losses) != 0 {
				t.Errorf("accepted: %v", losses)
			}
			writeAt(t, filepath.Join(tk.repoDir(), "long.txt"), text)
			a.noteSeen("long.txt", text)
			a.execute(context.Background(), deleteCall("long.txt"))
			if losses, _ := c.findLosses(context.Background(), tk); len(losses) != 1 {
				t.Errorf("deleted again: %v", losses)
			}
		}
	}
}

func TestNobodyWatches(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*Task, *Project)
		want bool
	}{
		{"a task a person started", func(tk *Task, _ *Project) { tk.CIFixRun = 0 }, false},
		{"a scheduled one", func(tk *Task, _ *Project) { tk.CIFixRun, tk.Unattended = 0, true }, true},
		{"a round of merging by itself", func(*Task, *Project) {}, true},
		{"the round before a follow-up", func(tk *Task, _ *Project) { tk.Round = 3 }, false},
		{"left to the person", func(tk *Task, _ *Project) { tk.FinishOff = true }, false},
		{"a fix after failing checks, without merging", func(_ *Task, p *Project) { p.Finish = nil }, false},
		{"a review alone", func(tk *Task, p *Project) { p.Finish, tk.ReviewOnly = nil, 2 }, true},
		{"a review of an earlier round", func(tk *Task, p *Project) { p.Finish, tk.ReviewOnly = nil, 1 }, false},
	} {
		c := testController(t)
		p := testProjectIn(t, c, "proj_t", "Shed")
		p.GitURL, p.GitPR, p.GitPush, p.GitTasks, p.GitBase = "https://github.com/o/r.git", true, true, true, "dev"
		p.Finish = &finishGrant{By: ownerID(p.Owner), Remote: p.GitURL, Base: "dev"}
		tk := &Task{ID: "t1", dir: t.TempDir(), ProjectID: p.ID, Owner: p.Owner, Round: 2, CIFixRun: 2, PR: "https://github.com/o/r/pull/1", GitBranch: "x", GitBase: "dev"}
		tc.set(tk, p)
		if got := c.nobodyWatches(tk); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// agentHub has the fixer work with tools: first is asked, then steps are made, each once.
func agentHub(c *Controller, asks *atomic.Int32, answered *atomic.Value, steps ...toolCall) {
	plain := c.inferStub
	c.settings.AgentOff = false
	var n atomic.Int32
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if !strings.HasPrefix(spec.Messages[0].Content, agentFixSystem) {
			if len(spec.Messages) > 0 && strings.HasPrefix(spec.Messages[0].Content, remarkSystem) {
				spec.Messages = slices.Clone(spec.Messages)
				spec.Messages[0].Content = remarkSystem
			}
			return plain(ctx, node, spec)
		}
		if last := spec.Messages[len(spec.Messages)-1]; last.Role == "tool" && strings.HasPrefix(last.Content, "The user answered") {
			answered.Store(last.Content)
		}
		i := int(n.Add(1)) - 1
		if i >= len(steps) {
			return &InferenceOutput{Text: "The second file is gone."}, nil
		}
		if steps[i].Name == "ask_user" {
			asks.Add(1)
		}
		return &InferenceOutput{ToolCalls: wireCalls([]toolCall{steps[i]})}, nil
	}
}

// secondFile is a finished task whose pull request brings two files for one thing, the case this was built for.
func secondFile(t *testing.T, c *Controller, p *Project, h *finishHub) *Task {
	t.Helper()
	h.say = func(system, user string) string {
		switch system {
		case pullReviewSystem:
			if strings.Contains(user, "=== twice.md ===") {
				return findings("twice.md", "+the same", "It says what a.txt says.")
			}
		case remarkSystem:
			if !strings.Contains(user, "+the same") {
				return `{"why":"gone","real":false}`
			}
		}
		return ""
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	writeAt(t, filepath.Join(a.repoDir(), "twice.md"), "the same\n"+bigFile(50))
	return a
}

// The review of a pull request finds a file too many. The fixer asks who may delete it, is told that nobody is there,
// deletes it, and the pull request goes on: with a merge, or without one when only a review was asked for.
func TestReviewDeletesAFileWithoutAsking(t *testing.T) {
	for _, only := range []bool{false, true} {
		c, p, h := finishFixture(t)
		var asks atomic.Int32
		var answered atomic.Value
		agentHub(c, &asks, &answered, call("q", "ask_user", `{"question":"Can you delete twice.md?"}`), call("r", "read_file", `{"path":"twice.md"}`), deleteCall("twice.md"))
		if only {
			p.mu.Lock()
			p.Finish = nil
			p.mu.Unlock()
		}
		a := secondFile(t, c, p, h)
		c.exportRound(a, p)
		if only {
			waitEvent(t, a, "CI: the checks on")
			if w := askReview(c, a.ID); w.Code != 200 {
				t.Fatal(w.Code, w.Body)
			}
			waitEvent(t, a, "found nothing to fix. It is not merged")
		} else {
			waitEvent(t, a, "The checks on dev passed after pull request #1")
		}
		a.waitStopped()
		branch := a.GitBranch
		if !only {
			branch = "dev"
		}
		if files := gitT(t, h.bare, "ls-tree", "--name-only", "-r", branch); strings.Contains(files, "twice.md") || !strings.Contains(files, "a.txt") {
			t.Errorf("only %v: %s has %q\n%s", only, branch, files, taskEvents(a))
		}
		said, _ := answered.Load().(string)
		if asks.Load() != 1 || !strings.Contains(said, "Decide yourself") || a.hasPendingAsk() || !hasEvent(a, "It wanted to ask: Can you delete twice.md?") {
			t.Errorf("only %v: asked %d times, %q\n%s", only, asks.Load(), said, taskEvents(a))
		}
	}
}

// A review that waits for an answer when the controller is updated goes on after the restart: by itself on a node's model,
// after Resume on a paid one, which a restart never spends money on.
func TestWaitingReviewGoesOnAfterARestart(t *testing.T) {
	for _, paid := range []bool{false, true} {
		c, p, h := finishFixture(t)
		var asks atomic.Int32
		var answered atomic.Value
		agentHub(c, &asks, &answered, call("r", "read_file", `{"path":"twice.md"}`), deleteCall("twice.md"))
		p.mu.Lock()
		p.Finish = nil
		p.mu.Unlock()
		a := secondFile(t, c, p, h)
		c.exportRound(a, p)
		waitEvent(t, a, "CI: the checks on")
		// as an earlier version left it: the fixer emptied the file, then asked
		if err := a.writeFile("twice.md", "the same\n"); err != nil {
			t.Fatal(err)
		}
		a.mu.Lock()
		a.Status, a.ReviewOnly, a.CIFixRun = "fixing", 1, 1
		a.SelfReview = &prReview{Round: 1, Fixes: 1, Remarks: []prRemark{{File: "twice.md", Quote: "the same", Problem: "Twice.", State: remarkOpen, Sum: "x"}}}
		a.addMsgLocked(TaskMessage{Role: "assistant", Kind: "agent_question", Text: "Can you delete twice.md?", Pending: true})
		if a.LossOK == nil {
			a.LossOK = map[string]string{"twice.md": contentSum("the same\n")} // a short file in the case at hand
		}
		if paid {
			a.Planner = "claude"
		}
		a.saveLocked()
		a.mu.Unlock()
		c.loadTasks()
		b := c.getTask(a.ID)
		t.Cleanup(func() { stopTaskAndWait(b) })
		if b.Status != "interrupted" || b.AutoResume == paid || b.hasPendingAsk() {
			t.Fatalf("paid %v: %s, auto %v", paid, b.Status, b.AutoResume)
		}
		if paid {
			continue
		}
		c.mu.Lock()
		c.lives["n"].conn = &nodeConn{} // its node is back
		c.mu.Unlock()
		c.autoResumeInterrupted(time.Minute, 10*time.Millisecond)
		waitEvent(t, b, "found nothing to fix. It is not merged")
		b.waitStopped()
		if files := gitT(t, h.bare, "ls-tree", "--name-only", "-r", b.GitBranch); strings.Contains(files, "twice.md") || b.Status != "done" {
			t.Errorf("%s, %q\n%s", b.Status, files, taskEvents(b))
		}
	}
}
