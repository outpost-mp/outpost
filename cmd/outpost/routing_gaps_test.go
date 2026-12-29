package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests that mutation testing (testing/mutate) showed were missing for the choice of a node, speed measurements and the
// routing model of the project chat.

func TestWhichNodeGetsASubtask(t *testing.T) {
	n := func(id string, tier int, speed float64) nodeScore { return nodeScore{ID: id, Tier: tier, Speed: speed} }
	for _, x := range []struct {
		name, how string
		free      []nodeScore
		want      string
	}{
		{"hard: strongest", "hard", []nodeScore{n("a", 2, 90), n("b", 3, 1)}, "b"},
		{"hard: then fastest", "hard", []nodeScore{n("a", 3, 5), n("b", 3, 9), n("c", 3, 7)}, "b"},
		{"hard: then by id", "hard", []nodeScore{n("b", 3, 5), n("a", 3, 5)}, "a"},
		{"easy: fastest", "easy", []nodeScore{n("a", 1, 5), n("b", 3, 9)}, "b"},
		{"easy: then weakest", "easy", []nodeScore{n("a", 3, 5), n("b", 2, 5)}, "b"},
		{"easy: then by id", "easy", []nodeScore{n("b", 2, 5), n("a", 2, 5)}, "a"},
		{"normal: tier over speed", "normal", []nodeScore{n("a", 1, 10), n("b", 3, 4)}, "b"},
		{"normal: speed breaks ties", "normal", []nodeScore{n("a", 2, 4), n("b", 2, 10), n("c", 2, 6)}, "b"},
		{"normal: a much faster one a tier down", "normal", []nodeScore{n("a", 3, 1), n("b", 2, 10)}, "b"},
		{"normal: not a little faster", "normal", []nodeScore{n("a", 3, 5), n("b", 2, 10)}, "a"},
		{"normal: over three times as fast", "normal", []nodeScore{n("a", 3, 3.3), n("b", 2, 10)}, "b"},
		{"normal: under three times as fast", "normal", []nodeScore{n("a", 3, 3.4), n("b", 2, 10)}, "a"},
		{"normal: never two tiers down", "normal", []nodeScore{n("a", 3, 0.1), n("b", 1, 100)}, "a"},
		{"normal: then by id", "normal", []nodeScore{n("b", 2, 5), n("a", 2, 5), n("c", 2, 5)}, "a"},
		{"none free", "normal", nil, ""},
	} {
		for _, steered := range []bool{false, true} {
			if got := chooseNodeSteered(x.how, x.free, x.free, 0, steered); got != x.want {
				t.Errorf("%s, scorecard %v: %q, want %q", x.name, steered, got, x.want)
			}
		}
	}
	// The scorecard: only with enough subtasks, compared with the average of those that have them.
	card := func(id string, tier int, speed, clean float64, count int) nodeScore {
		return nodeScore{ID: id, Tier: tier, Speed: speed, Clean: clean, CleanN: count}
	}
	good, bad := card("z-good", 2, 5, 0.4, scoreMinSubtasks), card("bad", 2, 5, 0.1, scoreMinSubtasks)
	for _, how := range []string{"hard", "normal", "easy"} {
		if got := chooseNodeSteered(how, []nodeScore{bad, good}, []nodeScore{bad, good}, 0, true); got != "z-good" {
			t.Errorf("%s with the scorecard: %q", how, got)
		}
		if got := chooseNodeSteered(how, []nodeScore{bad, good}, []nodeScore{bad, good}, 0, false); got != "bad" {
			t.Errorf("%s without it: %q", how, got)
		}
		few := good
		few.CleanN--
		if got := chooseNodeSteered(how, []nodeScore{bad, few}, []nodeScore{bad, few}, 0, true); got != "bad" && how != "easy" {
			t.Errorf("%s with one subtask too few: %q", how, got)
		}
	}
	if got := centered([]nodeScore{good, bad}, []nodeScore{good, bad, card("new", 2, 1, 1, 3)}); got[0].Clean < 0.649 || got[0].Clean > 0.651 || got[1].Clean < 0.349 || got[1].Clean > 0.351 {
		t.Errorf("%+v", got)
	}
	// Hard work waits for the strongest busy one, but not for ever; equal strength is not waited for.
	top, mid := n("top", 3, 1), n("mid", 2, 9)
	if got := chooseNodeSteered("hard", []nodeScore{mid}, []nodeScore{mid, top}, hardWait-1, true); got != "" {
		t.Error(got)
	}
	if got := chooseNodeSteered("hard", []nodeScore{mid}, []nodeScore{mid, top}, hardWait, true); got != "mid" {
		t.Error(got)
	}
	if got := chooseNodeSteered("hard", []nodeScore{mid}, []nodeScore{mid, n("same", 2, 99)}, 0, true); got != "mid" {
		t.Error(got)
	}
	// A reviewer: the fastest of those at least as strong, else the strongest one step weaker.
	w := n("w", 2, 1)
	if got := pickReviewer(w, []nodeScore{n("b", 2, 5), n("a", 2, 5), n("c", 3, 5)}); got != "a" {
		t.Error(got)
	}
	if got := pickReviewer(w, []nodeScore{n("b", 1, 5), n("a", 1, 7)}); got != "a" {
		t.Error(got)
	}
	tiny := []nodeScore{{ID: "t", Tier: 1, Tiny: true}, n("m", tierMedium, 1)}
	if got := withoutTiny(tiny); len(got) != 1 || got[0].ID != "m" {
		t.Errorf("%+v", got)
	}
	if got := withoutTiny([]nodeScore{{ID: "t", Tier: 1, Tiny: true}, n("s", 1, 1)}); len(got) != 2 {
		t.Errorf("%+v", got)
	}
	for name, tier := range map[string]int{"x-9b": tierMedium, "x-8.9b": tierSmall, "x-25b": tierLarge, "x-24b": tierMedium} {
		if got := guessTier(name, 0); got != tier {
			t.Errorf("%s: %d", name, got)
		}
	}
	if guessTier("x", 0) != tierMedium || guessTier("x", 1e9) != tierSmall || guessTier("x", 20e9) != tierLarge {
		t.Error("by the size of the file")
	}
}

func TestWhatRoutingKnowsOfANode(t *testing.T) {
	c := testController(t)
	c.dataDir = t.TempDir()
	c.models = map[string]*ModelRec{"set-1b": {Name: "set-1b", Tier: "Large"}, "auto-1b": {Name: "auto-1b"}}
	setHB(c, map[string]*Heartbeat{"a": {LoadedModel: "set-1b"}, "b": {LoadedModel: "auto-1b"}, "c": {LoadedModel: "gone-3b"}, "d": {}, "e": {LoadedModel: "mystery"}})
	c.nodes = map[string]*NodeRec{"a": {ID: "a", Bench: &NodeBench{Model: "set-1b", TokPerSec: 9}}, "b": {ID: "b", Bench: &NodeBench{Model: "other", TokPerSec: 9}}}
	setReserved(c, map[string]int{"b": exclusive})
	card := c.cardLog()
	card.mu.Lock()
	card.rows = map[string]*scoreRow{"set-1b\x00" + scoreLang("python"): {Subtasks: 40, Clean: 10}}
	card.mu.Unlock()
	got := c.scoreNodesLang([]string{"a", "b", "c", "d", "e", "none"}, "python")
	want := []nodeScore{{ID: "a", Tier: tierLarge, Speed: 9, Model: "set-1b", Clean: 0.25, CleanN: 40}, {ID: "b", Tier: tierSmall, Model: "auto-1b", Tiny: true}, {ID: "c", Tier: tierSmall, Model: "gone-3b"}, {ID: "d", Tier: tierMedium}, {ID: "e", Tier: tierMedium, Model: "mystery"}, {ID: "none", Tier: tierMedium}}
	if !slices.Equal(got, want) {
		t.Errorf("\n got %+v\nwant %+v", got, want)
	}
	var ids []string
	for _, s := range c.freeScores(got[:3], "a") {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []string{"c"}) {
		t.Errorf("free %v", ids)
	}
	// Speeds of real work: the first replaces a guess, later ones are averaged, and nothing is learned from nothing.
	c.recordSpeed("a", 0)
	c.recordSpeed("d", 5)
	c.recordSpeed("none", 5)
	if b := c.nodes["a"].Bench; b.TokPerSec != 9 || b.Samples != 0 {
		t.Errorf("%+v", b)
	}
	c.recordSpeed("a", 20)
	c.recordSpeed("a", 10)
	if b := c.nodes["a"].Bench; b.TokPerSec != 17 || b.Samples != 2 || !strings.Contains(textAt(c.nodesPath()), `"tok_per_s": 17`) {
		t.Errorf("%+v", b)
	}
}

func TestMeasuringANode(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{CPU: CPUInfo{Threads: 32}}
	var out atomic.Value
	var asked atomic.Value
	out.Store(InferenceOutput{TokensPerSec: 50, OutputTokens: 1, PromptTokens: 1000})
	answerNode(t, c, "n", func(_ context.Context, jd JobDispatch) JobResult {
		var spec InferenceSpec
		json.Unmarshal(jd.Spec, &spec)
		asked.Store(spec)
		time.Sleep(120 * time.Millisecond)
		if o := out.Load().(InferenceOutput); o.OutputTokens > 0 {
			return jobDone(o)
		}
		return jobFailed("the model crashed")
	})
	g := http.NewServeMux()
	g.HandleFunc("POST /{id}/benchmark", c.handleBenchmarkNode)
	g.HandleFunc("POST /{id}/recheck", c.handleGPURecheck)
	run := func() *NodeRec {
		t.Helper()
		if code, b := gcall(t, g, "POST", "/n/benchmark", ""); code != 202 {
			t.Fatalf("%d %s", code, b)
		}
		if code, b := gcall(t, g, "POST", "/n/benchmark", ""); code != 409 || !strings.Contains(string(b), "Cannot benchmark now: the node is busy") {
			t.Errorf("twice at once: %d %s", code, b)
		}
		waitFor(t, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return !c.nodes["n"].Benching && c.peekLiveLocked("n").reserved == 0
		})
		return c.nodes["n"]
	}
	b := run().Bench
	if b == nil || b.Model != "m" || b.GenTPS != 50 || b.TokPerSec != 50 || b.Light || b.PromptTPS < 200 || b.PromptTPS > 12000 || !strings.Contains(textAt(c.nodesPath()), `"gen_tps": 50`) {
		t.Errorf("%+v", b)
	}
	if spec := asked.Load().(InferenceSpec); spec.Params.MaxTokens != 256 || spec.Params.Temperature == nil || *spec.Params.Temperature != 0 {
		t.Errorf("%+v", spec.Params)
	}
	out.Store(InferenceOutput{OutputTokens: 1})
	if n := run(); n.BenchFail == nil || n.BenchFail.Model != "m" || !strings.Contains(n.BenchFail.Error, "too little") || n.Bench != b {
		t.Errorf("%+v", n.BenchFail)
	}
	out.Store(InferenceOutput{})
	if n := run(); !strings.Contains(n.BenchFail.Error, "the model crashed") {
		t.Errorf("%+v", n.BenchFail)
	}
	clearCooldowns(c)
	out.Store(InferenceOutput{TokensPerSec: 5, OutputTokens: 1, PromptTokens: 0})
	if n := run(); n.BenchFail != nil || n.Bench.GenTPS != 5 || n.Bench.PromptTPS != 0 || !n.Bench.Light {
		t.Errorf("after a failure the small one is used: %+v %+v", n.Bench, n.BenchFail)
	}
	if code, _ := gcall(t, g, "POST", "/n/recheck", ""); code != 202 {
		t.Error(code)
	}
	if code, _ := gcall(t, g, "POST", "/gone/recheck", ""); code != 409 {
		t.Error(code)
	}
	if code, b := gcall(t, g, "POST", "/gone/benchmark", ""); code != 409 || !strings.Contains(string(b), "offline") {
		t.Errorf("%d %s", code, b)
	}
}

func TestSettingTiersAndDifficulty(t *testing.T) {
	c := testController(t)
	c.dataDir = t.TempDir()
	c.models = map[string]*ModelRec{"m": {Name: "m", Status: "ready"}}
	tk := &Task{ID: "t", Status: "awaiting_approval", dir: t.TempDir(), Plan: &Plan{Subtasks: []PlanSubtask{{ID: "s1"}, {ID: "s2"}}},
		Messages: []TaskMessage{{Kind: "plan", Plan: &Plan{Subtasks: []PlanSubtask{{ID: "s2"}}}}, {Kind: "plan", Plan: &Plan{Subtasks: []PlanSubtask{{ID: "s1"}, {ID: "s2"}}}}, {Kind: "plan"}, {Kind: "text"}}}
	c.tasks = map[string]*Task{"t": tk}
	g := http.NewServeMux()
	g.HandleFunc("POST /m/{name}", c.handleSetModelTier)
	g.HandleFunc("POST /t/{id}", c.handleSetDifficulty)
	do := func(code int, path, body string) {
		t.Helper()
		if got, b := gcall(t, g, "POST", path, body); got != code {
			t.Errorf("%s %s: %d %s, want %d", path, body, got, b, code)
		}
	}
	do(400, "/m/m", `{"tier":"huge"}`)
	do(404, "/m/none", `{"tier":"large"}`)
	do(200, "/m/m", `{"tier":"Large"}`)
	if c.models["m"].Tier != "large" || !strings.Contains(textAt(filepath.Join(c.modelsStoreDir(), "m", "model.json")), `"large"`) {
		t.Errorf("%+v", c.models["m"])
	}
	do(200, "/m/m", `{"tier":""}`)
	if c.models["m"].Tier != "" {
		t.Error("the tier was not cleared")
	}
	do(404, "/t/none", `{"subtask":"s1","difficulty":"hard"}`)
	do(404, "/t/t", `{"subtask":"s9","difficulty":"hard"}`)
	do(200, "/t/t", `{"subtask":"s2","difficulty":"hard"}`)
	if s := tk.Plan.Subtasks; s[0].Difficulty != "" || s[1].Difficulty != "hard" || tk.Messages[1].Plan.Subtasks[1].Difficulty != "hard" || tk.Messages[0].Plan.Subtasks[0].Difficulty != "" || !strings.Contains(textAt(filepath.Join(tk.dir, "task.json")), `"hard"`) {
		t.Errorf("%+v", tk)
	}
	tk.Status = "running"
	do(409, "/t/t", `{"subtask":"s2","difficulty":"easy"}`)
}

// decideRig is a controller with a routing model in the library and a node that can run it.
func decideRig(t *testing.T, answer func(context.Context, JobDispatch) JobResult) *Controller {
	t.Helper()
	decideCoolUntil.Store(0)
	decideInTime()
	t.Cleanup(func() { decideCoolUntil.Store(0); decideInTime() })
	c := chatController(t)
	const dm = "nemotron-3.5-decision-8b-q4"
	c.models[dm] = &ModelRec{Name: dm, Status: "ready"}
	c.nodes["n"].Hello = &Hello{Runtime: &RuntimeInfo{Build: "b13560"}, RAMBytes: 32 << 30, Features: []string{"job.decide"}, Models: []ModelInfo{{Name: dm}}}
	c.projects = map[string]*Project{"p": {ID: "p", Name: "P"}}
	answerNode(t, c, "n", answer)
	return c
}

func TestAskingTheRoutingModel(t *testing.T) {
	var res atomic.Value
	c := decideRig(t, func(ctx context.Context, jd JobDispatch) JobResult {
		if r := res.Load().(JobResult); r.Status != "" {
			return r
		}
		<-ctx.Done()
		return JobResult{Status: "cancelled"}
	})
	opts := []DecideOption{{Key: "a"}, {Key: "b"}}
	ask := func(wait time.Duration) (*DecideOutput, error) {
		clearCooldowns(c)
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		return c.Decide(ctx, "state", "where?", opts)
	}
	res.Store(jobDone(DecideOutput{Choice: "b", Confidence: 0.9}))
	if out, err := ask(time.Minute); err != nil || out.Choice != "b" || out.Confidence != 0.9 {
		t.Fatalf("%+v %v", out, err)
	}
	c.mu.Lock()
	if c.peekLiveLocked("n").decideRan.IsZero() {
		t.Error("nobody knows it ran there")
	}
	c.mu.Unlock()
	for _, x := range []struct {
		r    JobResult
		want string
	}{{jobDone(DecideOutput{Choice: "z"}), "not offered"}, {jobFailed("no memory"), "no memory"}, {JobResult{Status: "timed_out"}, "decision timed_out"}, {JobResult{Status: "succeeded", Output: json.RawMessage("[]")}, "json"}} {
		res.Store(x.r)
		if out, err := ask(time.Minute); err == nil || out != nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%+v: %+v %v", x.r, out, err)
		}
	}
	res.Store(JobResult{})
	if _, err := ask(100 * time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	// Another pick on that node is waited for only as long as this one may take.
	lk, _ := decideNodeLocks.LoadOrStore("n", make(chan struct{}, 1))
	lk.(chan struct{}) <- struct{}{}
	if _, err := ask(100 * time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	<-lk.(chan struct{})
	var ei *ErrInfo
	if _, err := c.Decide(context.Background(), "", "where?", opts); !errors.As(err, &ei) || ei.Code != "bad_request" {
		t.Error(err)
	}
	c.mu.Lock()
	c.nodes["n"].Hello.Models = nil
	c.mu.Unlock()
	decideWarming.Store("n", struct{}{}) // no copy is started here
	defer decideWarming.Delete("n")
	if _, err := ask(time.Second); !errors.Is(err, errDecideNotReady) {
		t.Errorf("before the model is on the node: %v", err)
	}
	// Any model named like one, the first by name, when the catalog's is not there.
	c.models = map[string]*ModelRec{"z-decision-x": {Name: "z-decision-x", Status: "ready"}, "b-decision-x": {Name: "b-decision-x", Status: "ready"}, "a-decision-x": {Name: "a-decision-x", Status: "downloading"}, "plain": {Name: "plain", Status: "ready"}}
	if isDecisionName("z-decision-x") {
		if m := c.decideModelLocked(); m == nil || m.Name != "b-decision-x" {
			t.Errorf("%+v", m)
		}
	}
	c.models = nil
	if _, err := ask(time.Second); err == nil || !strings.Contains(err.Error(), "no decision model") {
		t.Error(err)
	}
	h := &Hello{RAMBytes: 9 << 30, Runtime: &RuntimeInfo{Build: "b13209"}}
	if decideNodeOK(h, "unknown") || decideNodeOK(&Hello{RAMBytes: 64 << 30, Runtime: &RuntimeInfo{Build: "custom"}}, "unknown") || decideNodeOK(&Hello{RAMBytes: 64 << 30}, "x") {
		t.Error("a node that cannot run it")
	}
	h.RAMBytes = 10 << 30
	if !decideNodeOK(h, "unknown") {
		t.Error("a node that just can")
	}
}

func TestWhatTheRoutingModelIsAsked(t *testing.T) {
	c := chatController(t)
	p := &Project{ID: "p", Name: "P", ConvChatID: "main"}
	c.projects = map[string]*Project{"p": p}
	main := &Chat{ID: "main", ProjectID: "p", Messages: []ChatMsg{
		{Role: "assistant", Text: "old news"}, {Role: "assistant", Text: "Shall I\nrun the tests?"}, {Role: "assistant"}, {Role: "user", Text: " yes "}, {Role: "assistant", Text: "later"}}}
	c.chats["main"] = main
	now := time.Now()
	th := func(id, title string, ago time.Duration, msgs ...ChatMsg) *Chat {
		x := &Chat{ID: id, Title: title, ProjectID: "p", ParentID: "main", Updated: now.Add(-ago), Messages: msgs}
		c.chats[id] = x
		return x
	}
	older := th("t1", "Older", time.Hour, ChatMsg{Role: "user", Text: "x"}, ChatMsg{Role: "assistant", Text: "It is\ndone."}, ChatMsg{Role: "assistant", Text: "half", Error: "broke"})
	newer := th("t2", "Newer", time.Minute, ChatMsg{Role: "user", Text: "nothing yet"})
	state, owner, opts, keys, ok := c.routeQuestionFor(p, main)
	if !ok || owner != " yes " || state != "Latest news in the project: Shall I run the tests?\nOwner's message in the project chat: yes" {
		t.Errorf("%v %q %q", ok, owner, state)
	}
	if len(opts) != 5 || opts[0].Key != "thread_1" || !strings.HasPrefix(opts[0].Text, "Newer [") || strings.Contains(opts[0].Text, ": ") || opts[1].Key != "thread_2" || !strings.HasPrefix(opts[1].Text, "Older [") || !strings.HasSuffix(opts[1].Text, "]: It is done.") ||
		opts[2].Key != routeNewTask || keys["thread_1"] != newer || keys["thread_2"] != older {
		t.Errorf("%+v", opts)
	}
	// Only so many threads, the newest; and when it all gets too long their answers are cut, not their names.
	for i := range maxThreadListed + 3 {
		th("x"+strings.Repeat("i", i+1), strings.Repeat("漢", 100), time.Second, ChatMsg{Role: "assistant", Text: strings.Repeat("字", 400)})
	}
	main.Messages[3].Text = strings.Repeat("語", routeStateChars+50)
	state, _, opts, keys, ok = c.routeQuestionFor(p, main)
	if !ok || len(opts) != maxThreadListed+3 || len(keys) != maxThreadListed || keys["thread_1"] == nil || strings.Count(state, "語") > routeStateChars {
		t.Errorf("%v: %d options, %d letters", ok, len(opts), strings.Count(state, "語"))
	}
	if bad := checkDecideSpec(DecideSpec{Model: "m", State: state, Instructions: routeQuestion, Options: opts}); bad != "" {
		t.Error(bad)
	}
	main.Messages = []ChatMsg{{Role: "user", Text: "  "}}
	if _, _, _, _, ok = c.routeQuestionFor(p, main); ok {
		t.Error("asked about nothing")
	}
	if c.routeThreadOK(p, "none", "t1") || c.routeSendStands(p, "none", "older", []toThreadBlock{{ref: "t1"}}) || c.routeSendStands(p, "main", "older", nil) || c.routeSendStands(p, "main", "older", []toThreadBlock{{ref: "nothing like it"}}) {
		t.Error("a thread that is not there")
	}
	if !c.routeSendStands(p, "main", "tell the OLDER one", []toThreadBlock{{ref: "t1"}}) {
		t.Error("the thread the owner named")
	}
	older.Title = ""
	if c.routeSendStands(p, "main", "anything", []toThreadBlock{{ref: "t1"}}) {
		t.Error("a thread without a name cannot be named")
	}
}

func TestAPickIsMadeInTheBackground(t *testing.T) {
	var res atomic.Value
	c := decideRig(t, func(ctx context.Context, jd JobDispatch) JobResult { return res.Load().(JobResult) })
	p := c.projects["p"]
	p.ConvChatID = "main"
	main := &Chat{ID: "main", ProjectID: "p", Messages: []ChatMsg{{Role: "user", Text: "go on"}}}
	c.chats["main"], c.chats["t1"] = main, &Chat{ID: "t1", Title: "Speed", ProjectID: "p", ParentID: "main"}
	pick := func(ch *Chat, r JobResult) *routePick {
		clearCooldowns(c)
		res.Store(r)
		c.startRouteDecision(p, ch)
		return c.takeRouteDecision(ch.ID, "go on")
	}
	if pk := pick(main, jobDone(DecideOutput{Choice: "thread_1", Confidence: 0.95})); pk == nil || *pk != (routePick{choice: "thread", conf: 0.95, threadID: "t1", title: "Speed"}) {
		t.Errorf("%+v", pk)
	}
	if pk := pick(main, jobDone(DecideOutput{Choice: routeNewTask, Confidence: 0.5})); pk == nil || pk.choice != routeNewTask || pk.threadID != "" {
		t.Errorf("%+v", pk)
	}
	if pk := pick(c.chats["t1"], jobDone(DecideOutput{Choice: routeNewTask})); pk != nil {
		t.Error("asked for a thread")
	}
	if pk := pick(main, JobResult{Status: "failed", Error: errf("bad_request", false, "too long")}); pk != nil || decideCooling() {
		t.Errorf("one message that is too long: %+v, resting %v", pk, decideCooling())
	}
	if pk := pick(main, jobFailed("broken")); pk != nil || !decideCooling() {
		t.Errorf("%+v, resting %v", pk, decideCooling())
	}
	if pk := pick(main, jobDone(DecideOutput{Choice: routeNewTask, Confidence: 1})); pk != nil {
		t.Error("asked while it rests")
	}
	// Picks that come too late: only several in a row rest it.
	decideCoolUntil.Store(0)
	for i := range int(decideSlowLimit) {
		if decideCooling() {
			t.Errorf("resting after %d", i)
		}
		decideTooSlow()
	}
	if !decideCooling() {
		t.Error("still asked")
	}
	// What the pick turns into.
	th := &routePick{choice: "thread", threadID: "t1", title: "Speed", conf: decideSure}
	if _, _, s, note := applyRoutePick(th, "a b c d", []string{"x"}, nil, nil); len(s) != 1 || s[0].message != "a b c d" || note != `Sent your message to the thread "Speed" instead of starting a task: the routing model is 80% sure it belongs there.` {
		t.Errorf("%+v %q", s, note)
	}
	th.conf = decideOverrule
	if _, _, s, _ := applyRoutePick(th, "yes please", nil, nil, []toThreadBlock{{ref: "t2", message: "look again"}}); s[0].ref != "t1" || s[0].message != "yes please\n\nlook again" {
		t.Errorf("%+v", s)
	}
	if _, _, s, _ := applyRoutePick(th, "yes", nil, []threadBlock{{title: "T", brief: "look at it"}}, nil); s[0].message != "yes\n\nlook at it" {
		t.Errorf("%+v", s)
	}
	if a, _, s, note := applyRoutePick(th, " ", nil, nil, nil); len(a)+len(s) != 0 || note != "" {
		t.Errorf("%v %v %q", a, s, note)
	}
	nt := &routePick{choice: routeNewThread, conf: 0.9}
	many := slices.Repeat([]string{"look here"}, maxChatThreads+2)
	if a, ts, _, _ := applyRoutePick(nt, "please look here", many, nil, nil); len(a) != 0 || len(ts) != maxChatThreads || ts[0].brief != "please look here" {
		t.Errorf("%v %+v", a, ts)
	}
	if a, ts, _, note := applyRoutePick(nt, "x", []string{"y"}, []threadBlock{{title: "T"}}, nil); len(a) != 1 || len(ts) != 1 || note != "" {
		t.Errorf("%v %+v %q", a, ts, note)
	}
}
