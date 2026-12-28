package main

// Many people at work at the same time: nobody's pile goes before everybody else's work.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// 60 right passwords at once from one address (a team behind a proxy) all sign in; wrong ones sent side by side get
// no more guesses than one after the other.
func TestManySignInsAtOnce(t *testing.T) {
	c := authTestController(t)
	count := func(n int, pw string) map[int]int {
		var mu sync.Mutex
		var wg sync.WaitGroup
		got := map[int]int{}
		for range n {
			wg.Go(func() {
				code := login(c, "192.0.2.9", pw).Code
				mu.Lock()
				got[code]++
				mu.Unlock()
			})
		}
		wg.Wait()
		return got
	}
	if got := count(60, "correct horse"); got[200] != 60 {
		t.Errorf("right passwords: %v", got)
	}
	if got := count(40, "nope"); got[401] != lockoutFails || got[429] != 40-lockoutFails {
		t.Errorf("wrong passwords: %v, want %d refused as wrong and the rest locked out", got, lockoutFails)
	}
	if len(c.loginBusy) != 0 {
		t.Errorf("sign-ins left counted as busy: %v", c.loginBusy)
	}
}

// A browser that is still signed in as a plain user can sign in as somebody else, or open an invite.
func TestSignedInUserMaySignInAgain(t *testing.T) {
	u := &User{ID: "u1", Name: "bea", Role: roleUser}
	for _, p := range [][2]string{{"POST", "/api/login"}, {"GET", "/api/invite/abc"}, {"POST", "/api/invite/abc"}, {"GET", "/api/setup"}} {
		c := chatController(t)
		called := false
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/login", func(http.ResponseWriter, *http.Request) { called = true })
		mux.HandleFunc("GET /api/setup", func(http.ResponseWriter, *http.Request) { called = true })
		mux.HandleFunc("GET /api/invite/{token}", func(http.ResponseWriter, *http.Request) { called = true })
		mux.HandleFunc("POST /api/invite/{token}", func(http.ResponseWriter, *http.Request) { called = true })
		h := c.scopeGate(mux)
		r := httptest.NewRequest(p[0], p[1], nil)
		c.withUser(r, u)
		h.ServeHTTP(httptest.NewRecorder(), r)
		if !called {
			t.Errorf("%s %s was refused", p[0], p[1])
		}
	}
}

// A task's subtask gets its turn among one person's pile of chats, on the only node.
func TestTaskGetsItsTurnAmongChats(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	c := r.c
	r.task.Owner, r.task.Subtasks[0].Status = "ann", "pending"
	var mu sync.Mutex
	var got []string
	note := func(who string) {
		mu.Lock()
		got = append(got, who)
		mu.Unlock()
	}
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		note("task")
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\nroll = 4\n<<<END>>>", FinishReason: "stop"}, nil
	}
	c.tryReserve("n1")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			id, err := c.acquireNodeWhere(asUser(ctx, "hog"), "auto", nil, nil, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			note("chat")
			time.Sleep(100 * time.Millisecond)
			c.releaseNode(id)
		})
	}
	wg.Go(func() { c.executeTask(ctx, r.task) })
	for c.line.count("n1") < 7 { // all of them wait
		if ctx.Err() != nil {
			t.Fatal("not everything stands in line")
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.releaseNode("n1")
	wg.Wait()
	if i := slices.Index(got, "task"); i < 0 || i > 1 {
		t.Errorf("went %v: the task belongs first or second\n%s", got, r.logs())
	}
}

// Loading a model waits for a moment without calls; a steady stream of them must not keep it out.
func TestModelLoadGetsItsTurn(t *testing.T) {
	c := chatController(t)
	// "n" has no connection, so the load itself fails at once, after its wait
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, uid := range []string{"a", "b", "c"} {
		wg.Go(func() {
			for ctx.Err() == nil {
				if c.reserveNode(ctx, uid, "n") == nil {
					time.Sleep(20 * time.Millisecond)
					c.releaseNode("n")
				}
			}
		})
	}
	for !c.isReserved("n") {
		time.Sleep(time.Millisecond)
	}
	err := c.loadWithPrefs(asUser(ctx, "d"), "n", ModelLoad{Name: "m"}, 30*time.Second)
	cancel()
	wg.Wait()
	if err == nil || err.Error() != msgNodeOffline {
		t.Errorf("the load did not get to the node: %v", err)
	}
}

// One person's four pictures and another's one, on one node: the one goes second.
func TestPicturesTakeTurns(t *testing.T) {
	c := genController(t)
	var specs []GenSpec
	var mu sync.Mutex
	fakeGenNode(t, c, "n", genTestPNG(t), &specs, &mu, func(GenSpec) *ErrInfo { return nil })
	mux := genMux(c)
	create := func(uid, body string) string {
		r := httptest.NewRequest("POST", "/api/images", strings.NewReader(body))
		c.withUser(r, &User{ID: uid, Name: uid, Role: roleUser})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out struct {
			Generation GenRec `json:"generation"`
		}
		if json.Unmarshal(w.Body.Bytes(), &out); w.Code != 201 {
			t.Fatalf("create: %d %s", w.Code, w.Body)
		}
		return out.Generation.ID
	}
	big := create("hog", `{"model":"flux1-schnell-q8","prompt":"many","count":4,"seed":100}`)
	for t0 := time.Now(); !time.Now().After(t0); { // the clock of Windows stands still for a while: which one was first must be known
	}
	one := create("one", `{"model":"flux1-schnell-q8","prompt":"single","count":1,"seed":900}`)
	runGenLoop(t, c)
	waitGen(t, c, big, "done")
	waitGen(t, c, one, "done")
	mu.Lock()
	defer mu.Unlock()
	var seeds []int64
	for _, s := range specs {
		seeds = append(seeds, int64(s.Seed))
	}
	if !slices.Equal(seeds, []int64{100, 900, 101, 102, 103}) {
		t.Errorf("pictures were made in the order %v", seeds)
	}
}

// Another person's running comparisons do not use up mine.
func TestComparisonLimitIsPerPerson(t *testing.T) {
	c := chatController(t)
	s := c.compares()
	for range maxCompares {
		id := newID("cmp")
		s.m[id] = &Compare{ID: id, Created: time.Now(), Owner: "hog"}
	}
	c.liveLocked("m").hb = &Heartbeat{LoadedModel: "x", InferenceRdy: true}
	c.nodes["m"] = &NodeRec{ID: "m", Name: "m"}
	c.liveLocked("m").conn, c.liveLocked("n").conn = &nodeConn{}, &nodeConn{}
	for _, uid := range []string{"hog", "one"} { // in this order: the comparison that starts takes the fake nodes offline
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"prompt":"hi","nodes":["n","m"]}`))
		c.withUser(r, &User{ID: uid, Name: uid, Role: roleUser})
		w := httptest.NewRecorder()
		c.handleCompareStart(w, r)
		if strings.Contains(w.Body.String(), "too many") != (uid == "hog") {
			t.Errorf("%s: %s", uid, w.Body)
		}
	}
	endComparisons(t, c)
}

// endComparisons stops the comparisons that were really started and waits for them.
func endComparisons(t *testing.T, c *Controller) {
	t.Helper()
	s := c.compares()
	waitUntil(t, "the comparisons to end", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		left := 0
		for _, x := range s.m {
			if x.cancel != nil && !x.Done {
				x.cancel()
				left++
			}
		}
		return left == 0
	})
}

// New tasks are planned on the node with the least to do among those with the same model, never on a weaker one.
func TestPlannersSpreadOverEqualNodes(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "big-32b", "n3": "small-4b"})
	c := r.c
	c.models["big-32b"], c.models["small-4b"] = &ModelRec{BytesTotal: 20 << 30}, &ModelRec{BytesTotal: 3 << 30}
	want := func(id string) {
		t.Helper()
		if got, err := c.autoPlanner(); err != nil || got != "node:"+id {
			t.Errorf("planner %s, want %s (%v)", got, id, err)
		}
	}
	want("n1")
	c.tryReserve("n1")
	want("n2")
	c.tryReserve("n2")
	want("n1") // both busy, the small one free
	s := c.line.join("a")
	c.line.want(s, []string{"n1"})
	want("n2")
}

// Commands go to the exec node with the fewest running jobs, and on from round to round when several are idle.
func TestLeastBusyExecNode(t *testing.T) {
	c := chatController(t)
	ids := []string{"a", "b", "c"}
	for i, want := range []string{"a", "b", "c", "a"} {
		if got := c.leastBusyFrom(ids, i); got != want {
			t.Errorf("round %d goes to %s, want %s", i, got, want)
		}
	}
	c.jobs = map[string]*JobRec{"j": {ID: "j", NodeID: "a", Status: "running"}}
	if got := c.leastBusy(ids); got != "b" {
		t.Errorf("with a busy the job goes to %s, want b", got)
	}
}

// A script that waits for its person takes only that person's places.
func TestScriptPlacesPerPerson(t *testing.T) {
	a, b := scriptSlotsOf("t-a"), scriptSlotsOf("t-b")
	a <- struct{}{}
	a <- struct{}{}
	defer func() { <-a; <-a }()
	select {
	case b <- struct{}{}:
		<-b
	default:
		t.Error("b's places are taken by a")
	}
	if len(a) != cap(a) || scriptSlotsOf("t-a") != a {
		t.Error("a has more places than two")
	}
}

// A subtask the planner has to write itself uses the only node while another subtask waits for it: the task must not
// stand in its own way.
func TestPlannerFallbackIsNotBlockedByItsOwnTask(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	tk := r.task
	tk.Planner, tk.Plan.Subtasks, tk.Subtasks = "node:n1", nil, nil
	for _, id := range []string{"s1", "s2", "s3"} {
		how := "write it"
		if id == "s1" {
			how = "write the first one" // the workers' answers to this one are useless
		}
		tk.Plan.Subtasks = append(tk.Plan.Subtasks, PlanSubtask{ID: id, Title: id, Files: []string{id + ".py"}, Instructions: how, Difficulty: "normal"})
		tk.Subtasks = append(tk.Subtasks, &SubtaskState{ID: id, Status: "pending"})
	}
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		all := ""
		for _, m := range spec.Messages {
			all += m.Content
		}
		if spec.Messages[0].Content == workerSystem && strings.Contains(all, "write the first one") {
			return &InferenceOutput{Text: "Sure, here is how.", FinishReason: "stop"}, nil
		}
		var out strings.Builder
		for _, id := range []string{"s1", "s2", "s3"} {
			out.WriteString("<<<FILE " + id + ".py>>>\nx = 1\n<<<END>>>\n")
		}
		return &InferenceOutput{Text: out.String(), FinishReason: "stop"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	r.c.executeTask(ctx, tk)
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if ctx.Err() != nil || !tk.Subtasks[0].ByPlanner || slices.ContainsFunc(tk.Subtasks, func(s *SubtaskState) bool { return s.Status != "done" }) {
		t.Errorf("the task did not finish with s1 by the planner\n%s", r.logs())
	}
}

// A task that waits for the big model does not stand in line for the tiny one, which it never takes: the tiny node
// stays open to everybody else.
func TestWaitingTaskLeavesTinyNodeToOthers(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b", "n2": "tiny-1b"})
	c := r.c
	r.task.Owner, r.task.Subtasks[0].Status = "ann", "pending"
	r.task.Plan.Subtasks[0].Difficulty = "easy" // an easy subtask settles for any model the pick offers it
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if node != "n1" {
			t.Errorf("the subtask ran on %s", node)
		}
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\nroll = 4\n<<<END>>>", FinishReason: "stop"}, nil
	}
	c.tryReserve("n1")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { c.executeTask(ctx, r.task) })
	for c.line.count("n1") < 1 {
		if ctx.Err() != nil {
			t.Fatal("the task does not stand in line")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := c.line.count("n2"); n != 0 {
		t.Errorf("%d calls stand in line for the tiny node; the task never takes it", n)
	}
	id, err := c.acquireNodeWhere(asUser(ctx, "bob"), "n2", nil, nil, 4*time.Second)
	if err != nil {
		t.Errorf("bob's call for the idle tiny node: %v", err)
	} else {
		c.releaseNode(id)
	}
	c.releaseNode("n1")
	wg.Wait()
}
