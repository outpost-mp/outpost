package main

// A question an agent asked outlives a restart of the controller, and does not hold an update (agent_keep.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// askRig is a task on a paid planner whose tests fail until dice.py says "roll = 3". replies are the planner's answers.
type askRig struct {
	*fixRig
	mu     sync.Mutex
	reqs   []string // what the planner was sent
	policy string   // the project's Agent commands, "" for a task without a project
}

func toolUse(id, name, input string) string {
	return fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":%s}`, id, name, input)
}

func toolReply(uses ...string) string {
	return `{"content":[` + strings.Join(uses, ",") + `],"usage":{"input_tokens":10,"output_tokens":5}}`
}

const doneReply = `{"content":[{"type":"text","text":"It rolls fairly now."}],"usage":{"input_tokens":10,"output_tokens":5}}`

func newAskRig(t *testing.T, replies ...string) *askRig {
	t.Helper()
	r := &askRig{fixRig: newFixRig(t, []ExecOutput{{}}, []string{""})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var b json.RawMessage
		_ = json.NewDecoder(req.Body).Decode(&b)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reqs = append(r.reqs, string(b))
		_, _ = w.Write([]byte(replies[min(len(r.reqs), len(replies))-1]))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	enc, err := r.c.encrypt("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	r.c.settings = defaultSettings()
	r.c.settings.AnthropicKeyEnc = enc
	now := time.Now()
	r.task.Planner, r.task.Approved, r.task.CapUSD = "claude", &now, 5
	r.task.Subtasks[0].Status = "done"
	r.c.tasks = map[string]*Task{"t1": r.task}
	r.wire(r.c)
	retireTasksAtCleanup(t, r.c)
	return r
}

func (r *askRig) wire(c *Controller) {
	if r.policy != "" { // the project's files are the task's own folder here
		c.projects = map[string]*Project{"p1": {ID: "p1", Name: "Dice", AgentCommands: r.policy, dir: filepath.Join(c.tasksDir(), "t1"), slot: make(chan struct{}, 1)}}
	}
	c.execStub = func(_ context.Context, _ string, argv []string, in []FileEntry) (*ExecOutput, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.cmds = append(r.cmds, strings.Join(argv, " "))
		for _, f := range in {
			if f.Path == "dice.py" && f.SHA256 == inlineFile("dice.py", []byte("roll = 3\n")).SHA256 {
				return &ExecOutput{StdoutTail: "OK"}, nil
			}
		}
		return &ExecOutput{ExitCode: 1, StdoutTail: "FAIL roll"}, nil
	}
}

func (r *askRig) paid() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reqs)
}

// until waits for ok, which is called with the task's lock held.
func until(t *testing.T, tk *Task, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(testPatience); ; time.Sleep(5 * time.Millisecond) {
		tk.mu.Lock()
		yes, status := ok(), tk.Status
		tk.mu.Unlock()
		if yes {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("not %s; the task is %s", what, status)
		}
	}
}

func (r *askRig) untilAsked(t *testing.T, tk *Task) (id string) {
	t.Helper()
	until(t, tk, "asked", func() bool {
		for _, m := range tk.Messages {
			if m.Pending && m.Told && tk.asks[m.ID] != nil && tk.kept[m.ID] != nil {
				id = m.ID
			}
		}
		return id != ""
	})
	return id
}

// restarted is the controller after a restart: a new one on a copy of the data as they are now.
func (r *askRig) restarted(t *testing.T) (*Controller, *Task) {
	t.Helper()
	r.task.flush()
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.CopyFS(dir, os.DirFS(r.c.dataDir)); err != nil {
		t.Fatal(err)
	}
	c := &Controller{dataDir: dir, nodes: r.c.nodes, models: map[string]*ModelRec{}, pipelines: map[string]*pipeline{}, settings: r.c.settings}
	endWorkAtCleanup(t, c)
	c.liveLocked("n1").conn = &nodeConn{}
	c.liveLocked("n1").hb = &Heartbeat{InferenceRdy: true, LoadedModel: "coder-30b"}
	r.wire(c)
	c.loadTasks()
	retireTasksAtCleanup(t, c)
	tk := c.tasks["t1"]
	if tk == nil {
		t.Fatal("the task is gone")
	}
	return c, tk
}

func answerAgent(t *testing.T, c *Controller, id, answer string, code int) {
	t.Helper()
	if w := post(c, c.handleAgentAnswer, "t1", fmt.Sprintf(`{"id":%q,"answer":%q}`, id, answer)); w.Code != code {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
}

const (
	editTo2 = `{"path":"dice.py","old_text":"roll = 1","new_text":"roll = 2"}`
	editTo3 = `{"path":"dice.py","old_text":"roll = 2","new_text":"roll = 3"}`
	askDice = `{"question":"A fair die or a loaded one?","options":["Fair","Loaded"]}`
)

func TestAQuestionOutlivesARestart(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u1", "edit_file", editTo2)), toolReply(toolUse("u2", "ask_user", askDice)),
		toolReply(toolUse("u3", "edit_file", editTo3)), doneReply)
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	if r.c.tasksBusy() {
		t.Error("a task that only waits for a person holds the update")
	}
	if !r.c.anyTaskWorking() {
		t.Error("it still counts as working elsewhere")
	}

	c, tk := r.restarted(t)
	if tk.Status != "interrupted" || tk.AutoResume || !tk.hasPendingAsk() || tk.PausedSaid != restartAsked || len(c.stoppedAtStart) != 0 {
		t.Fatalf("%s, resumes %v, open %v, %q, told %d", tk.Status, tk.AutoResume, tk.hasPendingAsk(), tk.PausedSaid, len(c.stoppedAtStart))
	}
	if it := taskStatusItem(tk); it.State != "needs" || it.Ask == nil || it.Ask.Msg != id || !strings.Contains(it.Line, "A fair die") {
		t.Errorf("the project chat says %+v", it)
	}
	if n := r.paid(); n != 2 {
		t.Fatalf("%d paid calls before the answer", n)
	}
	runs := len(r.cmds)
	answerAgent(t, c, id, "Fair", 200)
	answerAgent(t, c, id, "Loaded", 409)
	until(t, tk, "done", func() bool { return tk.Status == "done" })
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.TestStatus != "passed" || tk.FixRounds != 1 || len(tk.kept) != 0 || tk.hasPendingAsk() {
		t.Errorf("tests %s, %d rounds, kept %d", tk.TestStatus, tk.FixRounds, len(tk.kept))
	}
	if r.paid() != 4 || len(r.cmds) != runs+1 {
		t.Errorf("%d paid calls, %d test runs after the answer", r.paid(), len(r.cmds)-runs)
	}
	for _, want := range []string{"edited dice.py", "A fair die or a loaded one?", `"Fair"`} {
		if !strings.Contains(r.reqs[2], want) {
			t.Errorf("the agent did not go on from its question, no %q:\n%s", want, r.reqs[2])
		}
	}
	if left, _ := filepath.Glob(filepath.Join(tk.dir, "ask-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	asked := 0
	for _, m := range tk.Messages {
		if m.Kind == "agent_question" {
			asked++
		}
	}
	if asked != 1 {
		t.Errorf("asked %d times", asked)
	}
}

// Resume without an answer brings the agent back to its question, and pays for nothing.
func TestResumeWaitsAtTheQuestionAgain(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u1", "edit_file", editTo2)), toolReply(toolUse("u2", "ask_user", askDice)), toolReply(toolUse("u3", "edit_file", editTo3)), doneReply)
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	c, tk := r.restarted(t)
	if w := post(c, c.handleResumeTask, "t1", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if again := r.untilAsked(t, tk); again != id || r.paid() != 2 || c.tasksBusy() {
		t.Fatalf("asked %s, first %s, %d paid calls, busy %v", again, id, r.paid(), c.tasksBusy())
	}
	answerAgent(t, c, id, "Fair", 200)
	until(t, tk, "done", func() bool { return tk.Status == "done" && tk.TestStatus == "passed" })
}

// A command that waits for a yes is the same wait: it runs after the answer, once.
func TestACommandsYesOutlivesARestart(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u1", "run", `{"command":"rm -rf build && echo gone"}`), toolUse("u2", "edit_file", `{"path":"dice.py","old_text":"roll = 1","new_text":"roll = 3"}`)), doneReply)
	r.policy, r.task.ProjectID = "ask_all", "p1"
	r.wire(r.c)
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	if r.c.tasksBusy() {
		t.Error("holds the update")
	}
	c, tk := r.restarted(t)
	answerAgent(t, c, id, runOptionYes, 200)
	until(t, tk, "done", func() bool { return tk.Status == "done" && tk.TestStatus == "passed" })
	ran := 0
	for _, cmd := range r.cmds {
		ran += strings.Count(cmd, "rm -rf build")
	}
	if ran != 1 || r.paid() != 2 {
		t.Errorf("the command ran %d times, %d paid calls\n%q", ran, r.paid(), r.cmds)
	}
}

// Stopping the task, or a new request, ends the question.
func TestAStoppedTaskAsksNothing(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u2", "ask_user", askDice)))
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	c, tk := r.restarted(t)
	if w := post(c, c.handleCancelTask, "t1", `{}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	answerAgent(t, c, id, "Fair", 409)
	if left, _ := filepath.Glob(filepath.Join(tk.dir, "ask-*")); len(left) != 0 || tk.hasPendingAsk() || r.paid() != 1 {
		t.Errorf("left %v, open %v, %d paid calls", left, tk.hasPendingAsk(), r.paid())
	}
}

// A damaged file loses the conversation, not the task: it is as before, a click on Resume.
func TestADamagedQuestionIsClosed(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u2", "ask_user", askDice)))
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	if err := os.WriteFile(r.task.keptFile(id), []byte(`{"msg":"`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, tk := r.restarted(t)
	if tk.hasPendingAsk() || tk.Status != "interrupted" || tk.PausedSaid != restartStopped || len(c.stoppedAtStart) != 1 {
		t.Errorf("open %v, %s, %q", tk.hasPendingAsk(), tk.Status, tk.PausedSaid)
	}
}

// What else goes on in the task still holds the update.
func TestWhatStillHoldsAnUpdate(t *testing.T) {
	c := &Controller{}
	tk := &Task{ID: "t1", Status: "running", asks: map[string]chan string{"m1": nil}, kept: map[string]*keptAsk{"m1": {Msg: "m1"}},
		Subtasks: []*SubtaskState{{ID: "s1", Status: "running", Waiting: true}, {ID: "s2", Status: "pending"}, {ID: "s3", Status: "done"}}}
	c.tasks = map[string]*Task{"t1": tk}
	if c.tasksBusy() {
		t.Error("only a question is open")
	}
	for what, change := range map[string]func() func(){
		"another subtask":      func() func() { tk.Subtasks[1].Status = "running"; return func() { tk.Subtasks[1].Status = "pending" } },
		"a review":             func() func() { tk.Subtasks[2].Status = "reviewing"; return func() { tk.Subtasks[2].Status = "done" } },
		"an unsaved question":  func() func() { tk.asks["m2"] = nil; return func() { delete(tk.asks, "m2") } },
		"a model being loaded": func() func() { tk.ModelSwaps = []ModelSwap{{State: "loading"}}; return func() { tk.ModelSwaps = nil } },
		"a call to a model":    func() func() { l := taskLive.begin("t1", "", "x", "n", false); return func() { l.End() } },
		"an answered question": func() func() { delete(tk.asks, "m1"); return func() { tk.asks["m1"] = nil } },
	} {
		undo := change()
		if !c.tasksBusy() {
			t.Errorf("%s does not hold the update", what)
		}
		undo()
	}
}

// An investigating subtask goes on from its question too, on whatever node takes it.
func TestAnInvestigationsQuestionIsKept(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u1", "list_files", `{}`)), toolReply(toolUse("u2", "ask_user", askDice)), doneReply)
	spec := PlanSubtask{ID: "s1", Title: "look", Kind: "investigate", Instructions: "look"}
	r.task.Plan.Subtasks, r.task.Subtasks[0].Status = []PlanSubtask{spec}, "running"
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { _ = r.c.investigate(ctx, tk, spec, "") })
	id := r.untilAsked(t, r.task)
	if r.c.tasksBusy() {
		t.Error("holds the update")
	}
	c, tk := r.restarted(t)
	if tk.Subtasks[0].Status != "pending" || !tk.hasPendingAsk() {
		t.Fatalf("%s, open %v", tk.Subtasks[0].Status, tk.hasPendingAsk())
	}
	if err := tk.deliverAnswer(id, "Fair"); err != nil {
		t.Fatal(err)
	}
	if err := c.investigate(shortCtx(t), tk, spec, ""); err != nil {
		t.Fatal(err)
	}
	if r.paid() != 3 || !strings.Contains(r.reqs[2], `"Fair"`) || !strings.Contains(r.reqs[2], "dice.py (") || len(tk.kept) != 0 {
		t.Errorf("%d paid calls, kept %d\n%s", r.paid(), len(tk.kept), r.reqs[len(r.reqs)-1])
	}
}

// A fix after failing checks is taken back by a restart and starts again from its watch. It goes on from its question
// then, with the files it had changed, also when the answer came in between.
func TestACheckFixGoesOnFromItsQuestion(t *testing.T) {
	c := chatController(t)
	c.projects, c.tasks = map[string]*Project{}, map[string]*Task{}
	enc, _ := c.encrypt("tok")
	p := &Project{ID: "p1", Name: "demo", GitURL: "https://github.com/o/r.git", GitTokenEnc: enc, CIFixLimit: 3, slot: make(chan struct{}, 1), dir: t.TempDir()}
	c.projects[p.ID] = p
	writeAt(t, filepath.Join(p.repoDir(), "dice.py"), "roll = 1\n")
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.local"}, args...)...)
		cmd.Dir = p.repoDir()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	sha := git("rev-parse", "HEAD")
	var mu sync.Mutex
	var prompts []string
	steps := []toolCall{call("a", "edit_file", editTo2), call("b", "ask_user", askDice), call("c", "edit_file", editTo3)}
	c.inferStub = func(_ context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		b, _ := json.Marshal(spec)
		mu.Lock()
		defer mu.Unlock()
		prompts = append(prompts, string(b))
		if n := len(prompts); n <= len(steps) {
			return &InferenceOutput{ToolCalls: wireCalls(steps[n-1 : n])}, nil
		}
		return &InferenceOutput{Text: "It rolls fairly now."}, nil
	}
	first := &Task{ID: "t1", dir: filepath.Join(c.tasksDir(), "t1"), repo: p.repoDir(), ProjectID: p.ID, Round: 1, Planner: "node:n", Plan: &Plan{Title: "x"}, Status: "done"}
	if err := os.MkdirAll(first.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c.tasks[first.ID] = first
	fail := func(tk *Task) {
		c.ciFailed(tk, p, sha, 1, "build", "it rolls a one", nil, func(string, string, ...any) {})
	}
	fail(first)
	id := (&askRig{}).untilAsked(t, first)
	if c.tasksBusy() {
		t.Error("holds the update")
	}
	first.flush()
	c.loadTasks()
	p.slot = make(chan struct{}, 1) // the first run, which a restart would have ended, still has the old one
	first.mu.Lock()
	first.deleted = true // and saves nothing any more
	first.mu.Unlock()
	t.Cleanup(func() { stopTaskAndWait(first) })
	tk := c.getTask("t1")
	t.Cleanup(func() { stopTaskAndWait(tk) })
	if tk.Status != "done" || !tk.hasPendingAsk() || tk.CIBack == nil {
		t.Fatalf("%s, open %v", tk.Status, tk.hasPendingAsk())
	}
	answerAgent(t, c, id, "Fair", 200)
	if tk.statusNow() != "done" {
		t.Fatalf("the answer started something else: %s", tk.statusNow())
	}
	fail(tk)
	waitEvent(t, tk, "nothing new was pushed")
	mu.Lock()
	defer mu.Unlock()
	if len(prompts) < 4 || !strings.Contains(prompts[2], "The user answered") || !strings.Contains(prompts[2], "Fair") || textAt(filepath.Join(p.repoDir(), "dice.py")) != "roll = 3\n" {
		t.Errorf("%d calls, dice.py %q\n%s", len(prompts), textAt(filepath.Join(p.repoDir(), "dice.py")), taskEvents(tk))
	}
}

// A task on a node's model goes on by itself after a restart, but not past a question only a person can answer.
func TestALocalTaskWaitsForTheAnswerToo(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u2", "ask_user", askDice)))
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	r.task.mu.Lock()
	r.task.Planner = "node:n1"
	r.task.mu.Unlock()
	_, tk := r.restarted(t)
	if tk.AutoResume || tk.Status != "interrupted" {
		t.Errorf("%s, resumes by itself: %v", tk.Status, tk.AutoResume)
	}
	// Answered, but the controller goes down again before the task has started: nothing is left to ask.
	if err := tk.deliverAnswer(id, "Fair"); err != nil {
		t.Fatal(err)
	}
	r.c, r.task = &Controller{dataDir: filepath.Dir(filepath.Dir(tk.dir)), nodes: r.c.nodes, settings: r.c.settings}, tk
	if _, tk = r.restarted(t); tk.hasPendingAsk() || tk.keptFor(keepFix) == nil {
		t.Errorf("open %v, kept %v", tk.hasPendingAsk(), tk.kept)
	}
}

// A restart puts the files of a further try back, so a question of its fix round is not kept and holds the update.
func TestAQuestionInAFurtherTryHoldsTheUpdate(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u2", "ask_user", askDice)))
	r.task.TryNow = 2
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFixRoundsOnly(ctx, tk) })
	until(t, r.task, "asked", func() bool { return len(r.task.asks) == 1 })
	time.Sleep(50 * time.Millisecond)
	if !r.c.tasksBusy() || len(r.task.kept) != 0 {
		t.Error("the try would be lost")
	}
}

func (c *Controller) testAndFixRoundsOnly(ctx context.Context, tk *Task) {
	_, _ = c.testRounds(ctx, tk, tk.Plan, nil)
}

// An answer that comes while the controller is being replaced is kept, and nothing is begun that would be cut off.
func TestAnAnswerDuringTheRestartWaits(t *testing.T) {
	poll := holdPoll
	holdPoll = 5 * time.Millisecond
	t.Cleanup(func() { holdPoll = poll })
	r := newAskRig(t, toolReply(toolUse("u1", "run", `{"command":"echo once"}`), toolUse("u2", "edit_file", `{"path":"dice.py","old_text":"roll = 1","new_text":"roll = 3"}`)), doneReply)
	r.policy, r.task.ProjectID = "ask_all", "p1"
	r.wire(r.c)
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	h, err := r.c.holdForTransfers("update everything", "9.9.9", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	runs := len(r.cmds)
	r.mu.Unlock()
	answerAgent(t, r.c, id, runOptionYes, 200)
	time.Sleep(100 * time.Millisecond)
	r.mu.Lock()
	ran := len(r.cmds) - runs
	r.mu.Unlock()
	if ran != 0 || r.paid() != 1 {
		t.Fatalf("%d commands, %d paid calls while the controller restarts", ran, r.paid())
	}
	_, tk := r.restarted(t)
	if tk.hasPendingAsk() || tk.keptFor(keepFix) == nil || tk.Status != "interrupted" {
		t.Errorf("after the restart: open %v, %s", tk.hasPendingAsk(), tk.Status)
	}
	r.c.endHold(h, "failed", "it did not restart") // then the agent goes on here
	until(t, r.task, "done", func() bool { return r.task.Status == "done" && r.task.TestStatus == "passed" })
}

// A question the project chat had not heard of when the controller went down is told after it.
func TestAnUntoldQuestionIsToldAfterTheRestart(t *testing.T) {
	r := newAskRig(t, toolReply(toolUse("u2", "ask_user", askDice)))
	r.c.startTask(r.task, func(ctx context.Context, tk *Task) { r.c.testAndFix(ctx, tk) })
	id := r.untilAsked(t, r.task)
	told := func() bool {
		return slices.ContainsFunc(r.task.Messages, func(m TaskMessage) bool { return m.ID == id && m.Told })
	}
	until(t, r.task, "told", told)
	r.task.mu.Lock()
	for i := range r.task.Messages {
		r.task.Messages[i].Told = false
	}
	r.task.saveLocked()
	r.task.mu.Unlock()
	if c, _ := r.restarted(t); len(c.stoppedAtStart) != 1 {
		t.Errorf("told %d", len(c.stoppedAtStart))
	}
}
