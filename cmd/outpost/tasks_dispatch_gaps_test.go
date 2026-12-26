package main

// Handing out subtasks: who gets one, what the model is told, and what happens when a node, a model or a save fails.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// workRig runs a plan on fake nodes. answer gets the node and the whole prompt; a nil answer writes "from NODE" into every file asked for.
type workRig struct {
	*bonRig
	mu     sync.Mutex
	calls  []string // "node subtask"
	asks   map[string]string
	answer func(node, ask string) (*InferenceOutput, error)
}

func newWorkRig(t *testing.T, nodes map[string]string, subs ...PlanSubtask) *workRig {
	t.Helper()
	r := &workRig{bonRig: newBonRig(t, nodes), asks: map[string]string{}}
	t.Cleanup(r.task.flush)
	r.task.Status, r.task.Round = "running", 1
	r.task.Plan = &Plan{Title: "Dice", Summary: "Rolls dice.", Language: "python", Subtasks: subs}
	r.task.Subtasks = nil
	for _, s := range subs {
		r.task.Subtasks = append(r.task.Subtasks, &SubtaskState{ID: s.ID, Status: "pending"})
	}
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		ask := spec.Messages[len(spec.Messages)-1].Content
		id := ""
		if _, rest, ok := strings.Cut(ask, "\nYour subtask "); ok {
			id, _, _ = strings.Cut(rest, ":")
		}
		if spec.Messages[0].Content == reviewSystem {
			id = "review " + id
		}
		r.mu.Lock()
		r.calls, r.asks[id] = append(r.calls, node+" "+id), ask
		r.mu.Unlock()
		if strings.HasPrefix(id, "review") {
			return &InferenceOutput{Text: "<<<OK>>>", FinishReason: "stop"}, nil
		}
		if r.answer != nil {
			if out, err := r.answer(node, ask); out != nil || err != nil {
				return out, err
			}
		}
		_, list, _ := strings.Cut(ask, "\nWrite these files: ")
		list, _, _ = strings.Cut(list, "\n")
		return &InferenceOutput{Text: blocksFor(strings.Split(list, ", "), "from "+node+"\n"), FinishReason: "stop", OutputTokens: 12, TokensPerSec: 33}, nil
	}
	return r
}

func blocksFor(files []string, text string) string {
	var b strings.Builder
	for _, f := range files {
		b.WriteString("<<<FILE " + f + ">>>\n" + text + "<<<END>>>\n")
	}
	return b.String()
}

func sub(id string, files []string, after ...string) PlanSubtask {
	return PlanSubtask{ID: id, Title: "Part " + id, Files: files, Instructions: "do " + id, DependsOn: after}
}

func (r *workRig) states() string {
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	var out []string
	for _, s := range r.task.Subtasks {
		out = append(out, s.ID+"="+s.Status)
	}
	return r.task.Status + " " + strings.Join(out, " ")
}

func (r *workRig) file(name string) string { return textAt(filepath.Join(r.task.repoDir(), name)) }

func TestSubtasksRunInOrderAndSeeEarlierFiles(t *testing.T) {
	a, b := sub("s1", []string{"dice.py"}), sub("s2", []string{"main.py", "test_main.py"}, "s1")
	r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, b, a)
	r.task.Review = true
	r.task.Plan.TestCommand = ""
	r.task.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: "Fair dice only", Round: 1})
	r.task.Steering = []string{"no emoji"}
	r.task.Plan.Assumptions = []Assumption{{Topic: "Sides", Choice: "six"}}
	writeAt(t, filepath.Join(r.task.repoDir(), "main.py"), "print('old')\n")
	r.c.executeTask(shortCtx(t), r.task)
	if got := r.states(); got != "done s2=done s1=done" || !slices.Equal(r.calls, []string{"n1 s1", "n1 s2"}) {
		t.Fatalf("%s, calls %v\n%s", got, r.calls, r.logs())
	}
	for _, w := range []string{"Project: Dice\nRolls dice.\nLanguage: python\n", "Fair dice only", "- s1 Part s1: dice.py", "Your subtask s2: Part s2\nThe planner's notes for it", "the user's words are right:\ndo s2", "checked against it", "Decided for this project where the request left it open:\n- Sides: six\n", "only the rule under test",
		"take every expected value from what the user asked for", "no emoji", "Current content of the existing files", "print('old')",
		"Files you depend on (already written):\n<<<FILE dice.py>>>\nfrom n1\n<<<END>>>"} {
		if !strings.Contains(r.asks["s2"], w) {
			t.Errorf("the model was not told %q:\n%s", w, r.asks["s2"])
		}
	}
	for _, w := range []string{"take every expected value", "Files you depend on", "Current content", "Tests run with"} {
		if strings.Contains(r.asks["s1"], w) {
			t.Errorf("s1 was told %q", w)
		}
	}
	st := r.task.subtask("s1")
	if st.Node != "n1" || st.NodeName != "n1" || st.Model != "coder-30b" || st.TokPerSec != 33 || st.Attempts != 1 || st.Started == nil || st.Ended == nil || st.Error != "" {
		t.Errorf("%+v", st)
	}
	if !strings.Contains(st.ReviewNote, "no second node") {
		t.Errorf("not sent to a review: %+v", st)
	}
	if got := sortedCopy(r.task.Touched); !slices.Equal(got, []string{"dice.py", "main.py", "test_main.py"}) {
		t.Errorf("touched %v", got)
	}
	if r.c.isReserved("n1") {
		t.Error("the node is still kept")
	}
}

func TestATestCommandIsShownToTheWorkers(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "m"}, sub("s1", []string{"a.py"}))
	r.task.Plan.TestCommand = "make check"
	if p := r.c.subtaskPromptWith(r.task, r.task.Plan.Subtasks[0], 9000, true); !strings.Contains(p, "Tests run with: make check\n") {
		t.Error(p)
	}
}

// Large files are cut to the model's room and the cut is said, for its own files and those it builds on.
func TestLargeFilesAreCutForAWorker(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "m"}, sub("s1", []string{"dep.txt", "dep2.txt", "gone.txt"}), sub("s2", []string{"own.txt"}, "s1"))
	repo := r.task.repoDir()
	writeAt(t, filepath.Join(repo, "own.txt"), strings.Repeat("o", 5000))
	writeAt(t, filepath.Join(repo, "dep.txt"), strings.Repeat("d", 5000))
	writeAt(t, filepath.Join(repo, "dep2.txt"), "second\n")
	spec := r.task.Plan.Subtasks[1]
	p := r.c.subtaskPromptWith(r.task, spec, 6000, true)
	if n := strings.Count(p, "o"); n < 2000 || n > 3200 || !strings.Contains(p, "o\n…(truncated)\n") {
		t.Errorf("shown %d of its own file", n)
	}
	if !strings.Contains(p, "second\n") || len(p) > 6200 {
		t.Errorf("%d bytes:\n%s", len(p), p)
	}
	writeAt(t, filepath.Join(repo, "own.txt"), "own\n")
	p = r.c.subtaskPromptWith(r.task, spec, 5500, true)
	if n := strings.Count(p, "d"); n < 4000 || n > 5000 || len(p) > 5700 || !strings.Contains(p, "d\n…(truncated)\n<<<END>>>") ||
		!strings.Contains(p, "<<<FILE dep2.txt>>>\n(omitted to fit the context window)\n<<<END>>>") || !promptWasCut(p) {
		t.Errorf("%d bytes, %d of the first one", len(p), n)
	}
	if strings.Contains(p, "gone.txt>>>") {
		t.Error("shows a file that is not there")
	}
	writeAt(t, filepath.Join(repo, "own.txt"), strings.Repeat("o", 5000))
	p = r.c.subtaskPromptWith(r.task, spec, 60000, true)
	if promptWasCut(p) || !strings.Contains(p, strings.Repeat("o", 5000)) || !strings.Contains(p, strings.Repeat("d", 5000)) || !strings.Contains(p, "second\n") {
		t.Error("cut although there is room")
	}
	if p = r.c.subtaskPromptWith(r.task, spec, 60000, false); strings.Contains(p, "ooo") {
		t.Error("shown although not wanted")
	}
	// The person is told once that the model did not see everything.
	writeAt(t, filepath.Join(repo, "own.txt"), strings.Repeat("o\n", 9000))
	r.task.Subtasks[0].Status = "done"
	r.c.executeTask(shortCtx(t), r.task)
	if n := strings.Count(r.logs(), "some file content was cut"); n != 1 || !strings.Contains(r.logs(), "the existing files it changes are 17 KB") {
		t.Errorf("said %d times:\n%s", n, r.logs())
	}
}

func TestASubtaskWithItsNoteAndTheChosenNode(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "coder-30b", "n2": "coder-3b"}, sub("s1", []string{"dice.py"}), sub("s2", []string{"b.py"}))
	*r.task.Subtasks[0] = SubtaskState{ID: "s1", Status: "pending", Prefer: "n2", RedoNote: "use randint"}
	*r.task.Subtasks[1] = SubtaskState{ID: "s2", Status: "done", RedoNote: "old"}
	r.c.executeTask(shortCtx(t), r.task)
	if !slices.Equal(r.calls, []string{"n2 s1"}) || !strings.Contains(r.asks["s1"], "Note from the user for this redo: use randint") {
		t.Errorf("%v\n%s", r.calls, r.asks["s1"])
	}
	if r.states() != "done s1=done s2=done" {
		t.Errorf("%s\n%s", r.states(), r.logs())
	}
}

func TestASubtaskGivenToThePlanner(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, sub("s1", []string{"dice.py"}))
	r.task.Planner = "node:n1"
	r.task.Subtasks[0].Prefer = "planner"
	r.c.executeTask(shortCtx(t), r.task)
	if st := r.task.subtask("s1"); st.Status != "done" || !st.ByPlanner || st.NodeName != "the planner" || len(r.calls) != 1 {
		t.Errorf("%+v, %v", st, r.calls)
	}
	if r.states() != "done s1=done" {
		t.Error(r.states())
	}
}

// A node that goes away hands the subtask back: it runs again and is not a failure.
func TestASubtaskGoesBackWhenItsNodeGoesAway(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "coder-30b", "n2": "coder-30b"}, sub("s1", []string{"dice.py"}))
	first := ""
	r.answer = func(node, ask string) (*InferenceOutput, error) {
		if first == "" {
			first = node
			return nil, &ErrInfo{Code: "lost", Message: "gone"}
		}
		return nil, nil
	}
	r.c.executeTask(shortCtx(t), r.task)
	st := r.task.subtask("s1")
	if st.Status != "done" || st.Node == first || st.ByPlanner || len(r.calls) != 2 || !strings.Contains(r.logs(), "goes back in the queue") {
		t.Errorf("%+v after %s, %v", st, first, r.calls)
	}
}

// A subtask nobody can write fails the task; the ones that need it never start, and finished files stay.
func TestASubtaskNobodyCanWrite(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, sub("s1", []string{"a.py"}), sub("s2", []string{"b.py"}), sub("s3", []string{"c.py"}, "s2"))
	r.task.Planner = "node:n1"
	r.answer = func(node, ask string) (*InferenceOutput, error) {
		if strings.Contains(ask, "Your subtask s2") {
			return &InferenceOutput{Text: "I cannot.", FinishReason: "stop"}, nil
		}
		return nil, nil
	}
	r.c.executeTask(shortCtx(t), r.task)
	if got := r.states(); got != "failed s1=done s2=failed s3=pending" {
		t.Fatalf("%s\n%s", got, r.logs())
	}
	if !strings.Contains(r.task.Error, "depend on subtasks that failed") || r.file("a.py") != "from n1\n" {
		t.Errorf("%q, a.py %q", r.task.Error, r.file("a.py"))
	}
	if st := r.task.subtask("s2"); !strings.Contains(st.Error, "did not write b.py") || st.Ended == nil {
		t.Errorf("%+v", st)
	}
	if there(filepath.Join(r.task.dir, "result.zip")) {
		t.Error("offered as finished")
	}

	// Without one that waits for it the failure itself is the reason.
	r = newWorkRig(t, map[string]string{"n1": "coder-30b"}, sub("s1", []string{"a.py"}))
	r.task.Planner = "node:n1"
	r.answer = func(string, string) (*InferenceOutput, error) {
		return &InferenceOutput{Text: "No.", FinishReason: "stop"}, nil
	}
	r.c.executeTask(shortCtx(t), r.task)
	if r.states() != "failed s1=failed" || !strings.Contains(r.task.Error, "1 subtask could not be completed") {
		t.Errorf("%s: %q", r.states(), r.task.Error)
	}
}

// When the workers cannot write a subtask the planner does.
func TestThePlannerWritesWhatTheWorkersCannot(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, sub("s1", []string{"a.py", "empty/__init__.py"}))
	r.task.Planner = "node:n1"
	writeAt(t, filepath.Join(r.task.repoDir(), "README.md"), "# Dice readme\n")
	n := 0
	r.answer = func(node, ask string) (*InferenceOutput, error) {
		if strings.Contains(ask, "Current project files:") {
			if !strings.Contains(ask, "# Dice readme") {
				t.Error("the planner does not see the project")
			}
			return &InferenceOutput{Text: "<<<FILE ./a.py>>>\nby the planner\n<<<END>>>\n<<<FILE empty/__init__.py>>>\n<<<END>>>", FinishReason: "stop"}, nil
		}
		n++
		return nil, errors.New("too hard")
	}
	r.c.executeTask(shortCtx(t), r.task)
	st := r.task.subtask("s1")
	if r.states() != "done s1=done" || !st.ByPlanner || st.Error != "" || st.Ended == nil || n != workerAttempts || st.Attempts != workerAttempts {
		t.Errorf("%s after %d tries: %+v\n%s", r.states(), n, st, r.logs())
	}
	if r.file("a.py") != "by the planner\n" || !there(filepath.Join(r.task.repoDir(), "empty", "__init__.py")) || !slices.Contains(r.task.Touched, "a.py") {
		t.Errorf("a.py %q, touched %v", r.file("a.py"), r.task.Touched)
	}
}

func TestATaskWithoutAPlanOrAModel(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "m"}, sub("s1", []string{"a.py"}))
	plan := r.task.Plan
	r.task.Plan = nil
	r.c.executeTask(shortCtx(t), r.task)
	if r.task.Status != "failed" || !strings.Contains(r.task.Error, "no plan") {
		t.Errorf("%s %q", r.task.Status, r.task.Error)
	}
	for label, want := range map[string]string{"": "Waiting for a node with a loaded model", "gpu": `Waiting for a node labelled "gpu"`} {
		r = newWorkRig(t, map[string]string{"n1": "m"}, plan.Subtasks...)
		r.task.NodeLabel = label
		if label == "" {
			r.c.liveLocked("n1").hb.LoadedModel, r.c.liveLocked("n1").hb.InferenceRdy = "", false
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		r.c.executeTask(ctx, r.task)
		cancel()
		if n := strings.Count(r.logs(), want); n != 1 || len(r.calls) != 0 || r.states() != "running s1=pending" {
			t.Errorf("%q said %d times, %s, calls %v", want, n, r.states(), r.calls)
		}
	}
}

// Answers that are not whole: what is there is kept, and only the rest is asked for again.
func TestAnAnswerWithAFileMissing(t *testing.T) {
	for name, x := range map[string]struct {
		first InferenceOutput
		says  []string
		log   string
	}{
		"left out":  {InferenceOutput{FinishReason: "stop"}, []string{"did not include complete content for: test_b.py."}, "asking for the rest"},
		"cut off":   {InferenceOutput{FinishReason: "length"}, []string{"too long and was cut off", "Write far fewer tests"}, "giving it more room"},
		"in a loop": {InferenceOutput{FinishReason: repeatFinish}, []string{"got stuck repeating the same lines"}, "asking for the rest"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, sub("s1", []string{"a.py", "test_b.py"}))
			var asks []string
			r.answer = func(node, ask string) (*InferenceOutput, error) {
				if asks = append(asks, ask); len(asks) == 1 {
					out := x.first
					out.Text = "<<<FILE ./a.py>>>\nfirst a\n<<<END>>>\n"
					return &out, nil
				}
				return &InferenceOutput{Text: "<<<FILE test_b.py>>>\nthen b\n<<<END>>>", FinishReason: "stop"}, nil
			}
			r.c.executeTask(shortCtx(t), r.task)
			if len(asks) != 2 || r.file("a.py") != "first a\n" || r.file("test_b.py") != "then b\n" || r.task.subtask("s1").Attempts != 2 {
				t.Fatalf("asked %d times, a %q, b %q\n%s", len(asks), r.file("a.py"), r.file("test_b.py"), r.logs())
			}
			for _, w := range append(x.says, "Saved from your previous answers (do not write these again):\n<<<FILE a.py>>>\nfirst a\n") {
				if !strings.Contains(asks[1], w) {
					t.Errorf("not told %q:\n%s", w, asks[1])
				}
			}
			if _, skeleton, _ := strings.Cut(asks[1], "Answer with exactly these blocks"); strings.Contains(skeleton, "FILE a.py") || !strings.Contains(skeleton, "FILE test_b.py") {
				t.Errorf("asked for %s", skeleton)
			}
			if !strings.Contains(r.logs(), x.log) {
				t.Errorf("log:\n%s", r.logs())
			}
		})
	}
}

// A file that already existed keeps its mode, so a script can still be run; a path that is a folder is refused.
func TestWritingAProjectFile(t *testing.T) {
	repo := t.TempDir()
	writeAt(t, filepath.Join(repo, "run.sh"), "old\n")
	if err := os.Chmod(filepath.Join(repo, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"run.sh", "deep/er/new.txt"} {
		if err := writeRepoFile(repo, f, "new\n"); err != nil || textAt(filepath.Join(repo, f)) != "new\n" {
			t.Errorf("%s: %v", f, err)
		}
	}
	if st, _ := os.Stat(filepath.Join(repo, "run.sh")); st.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", st.Mode())
	}
	for _, f := range []string{"../out.txt", ".git/config", "run.sh/x", "deep"} {
		if writeRepoFile(repo, f, "x") == nil {
			t.Errorf("%s was written", f)
		}
	}
}

// Which nodes have room for the files a subtask changes and builds on.
func TestNodesWithRoomForTheFiles(t *testing.T) {
	r := newWorkRig(t, map[string]string{"big": "coder-30b", "small": "coder-30b", "weak": "coder-3b"},
		sub("s1", []string{"dep.txt"}), sub("s2", []string{"own.txt"}, "s1"))
	c := r.c
	c.nodes["big"].LoadPrefs = &ModelLoad{Ctx: 65536}
	c.nodes["weak"].LoadPrefs = &ModelLoad{Ctx: 65536}
	room := workerRoom(8192)
	if room < 3000 || workerRoom(4096) >= room || workerRoom(65536) < 80000 {
		t.Fatalf("room %d, %d, %d", room, workerRoom(4096), workerRoom(65536))
	}
	all := c.scoreNodes([]string{"big", "small", "weak"})
	pick := func(own, dep int, waited time.Duration, ns []nodeScore) string {
		writeAt(t, filepath.Join(r.task.repoDir(), "own.txt"), strings.Repeat("x", own))
		writeAt(t, filepath.Join(r.task.repoDir(), "dep.txt"), strings.Repeat("x", dep))
		var ids []string
		for _, n := range c.roomyNodes(r.task, r.task.Plan.Subtasks[1], ns, all, waited, nil) {
			ids = append(ids, n.ID)
		}
		return strings.Join(ids, " ")
	}
	for _, x := range []struct {
		own, dep int
		waited   time.Duration
		want     string
	}{
		{10, 10, 0, "big small weak"}, {room, 0, 0, "big small weak"}, {room + 1, 0, 0, "big weak"}, {room - 10, 11, 0, "big weak"}, {room + 1, 0, weakWait, "big small weak"},
		{200000, 0, 0, "big small weak"}, // no node has room, so any will do
	} {
		if got := pick(x.own, x.dep, x.waited, all); got != x.want {
			t.Errorf("%d + %d bytes after %v: %q, want %q", x.own, x.dep, x.waited, got, x.want)
		}
	}
	// A roomy node with a much weaker model does not keep the small-context one waiting.
	all = c.scoreNodes([]string{"small", "weak"})
	if got := pick(room+1, 0, 0, all); got != "small weak" {
		t.Errorf("%q", got)
	}
}

// A task that waits for a node wakes one whose hours open meanwhile, and one that did not get the first packet.
func TestWaitingTaskKeepsLookingForSleepingNodes(t *testing.T) {
	for name, tc := range map[string]struct {
		hours *WorkHours
		then  func(c *Controller)
		want  int
	}{
		"hours open":  {&WorkHours{From: "00:00", To: "00:01", Days: []int{(int(time.Now().Weekday()) + 3) % 7}}, func(c *Controller) { c.nodes["n1"].Hours = nil }, 2},
		"packet lost": {nil, func(c *Controller) { c.liveLocked("n1").woken = time.Now().Add(-2 * wakeEvery) }, 4},
	} {
		t.Run(name, func(t *testing.T) {
			sent := stubWake(t)
			r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, sub("s1", []string{"a.py"}))
			c, now := r.c, time.Now()
			c.mu.Lock()
			n := c.nodes["n1"]
			n.AsleepSince, n.SleepAfter, n.LastAddr = &now, "30m", "192.0.2.17:5000"
			n.Hello, n.Hours = &Hello{MACs: []string{"aa:bb:cc:dd:ee:ff"}}, tc.hours
			c.liveLocked("n1").conn = nil
			c.mu.Unlock()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); c.executeTask(ctx, r.task) }()
			defer func() { cancel(); <-done }()
			said := func() int {
				r.task.mu.Lock()
				defer r.task.mu.Unlock()
				return strings.Count(r.logs(), "Waiting for a node")
			}
			waitFor(t, func() bool { return said() > 0 })
			if tc.want == 4 {
				waitFor(t, func() bool { return sent() == 2 })
				waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return !c.peekLiveLocked("n1").woken.IsZero() })
			}
			c.mu.Lock()
			tc.then(c)
			c.mu.Unlock()
			waitFor(t, func() bool { return sent() >= tc.want })
			if n := said(); n != 1 {
				t.Errorf("said %d times that it waits", n)
			}
		})
	}
}
