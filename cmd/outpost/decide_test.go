package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDecide answers "decide" jobs on the fake node of chat_test.go when set.
var fakeDecide atomic.Pointer[func(JobDispatch) JobResult]

func TestParseDecide(t *testing.T) {
	opts := map[string]bool{"a": true, "b": true}
	got, err := parseDecide([]byte(`{"answers":{"q":{"type":"choice","choice":"b","probabilities":{"a":0.1,"b":0.9},"confidence":0.8}}}`), opts)
	if err != nil || got.Choice != "b" || got.Confidence != 0.8 || got.Probabilities["b"] != 0.9 {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, bad := range []string{
		`not json`,
		`{"answers":{}}`,
		`{"answers":{"q":{"choice":"c","confidence":0.9}}}`,
		`{"answers":{"q":{"choice":"a","probabilities":{"z":0.5}}}}`,
		`{"answers":{"q":{"choice":"a","probabilities":{"a":1.5}}}}`,
		`{"answers":{"q":{"choice":"a","confidence":2}}}`,
	} {
		if _, err := parseDecide([]byte(bad), opts); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestDecideServerArgs(t *testing.T) {
	a := decideServerArgs("/m.gguf", 9000, "nemotron")
	if i := slices.Index(a, "-ngl"); i < 0 || a[i+1] != "0" {
		t.Errorf("a decision model runs on the CPU: %v", a)
	}
	// A bidirectional read must fit in one batch: -b and -ub as big as -c (probe: 684 tokens were refused at 512).
	for _, f := range []string{"-c", "-b", "-ub"} {
		if i := slices.Index(a, f); i < 0 || a[i+1] != "4096" {
			t.Errorf("%s must be 4096: %v", f, a)
		}
	}
	if slices.Contains(a, "--embeddings") || slices.Contains(a, "--reranking") {
		t.Errorf("not an embedding or reranking server: %v", a)
	}
}

func TestCheckDecideSpec(t *testing.T) {
	ok := DecideSpec{Model: "m", State: "s", Instructions: "q", Options: []DecideOption{{Key: "a"}, {Key: "b", Text: "x"}}}
	if bad := checkDecideSpec(ok); bad != "" {
		t.Fatal(bad)
	}
	var many []DecideOption
	for i := 0; i < 40; i++ {
		many = append(many, DecideOption{Key: strings.Repeat("o", i+1)})
	}
	for _, s := range []DecideSpec{
		{State: "s", Instructions: "q", Options: ok.Options},
		{Model: "m", Instructions: "q", Options: ok.Options},
		{Model: "m", State: "s", Options: ok.Options},
		{Model: "m", State: "s", Instructions: "q", Options: []DecideOption{{Key: "a"}}},
		{Model: "m", State: "s", Instructions: "q", Options: []DecideOption{{Key: "a"}, {Key: "a"}}},
		{Model: "m", State: "s", Instructions: "q", Options: many},
		{Model: "m", State: "s", Instructions: "q", Options: []DecideOption{{Key: "a"}, {Key: " "}}},
		{Model: "m", State: strings.Repeat("x", decideMaxChars), Instructions: "q", Options: ok.Options},
	} {
		if checkDecideSpec(s) == "" {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestDecisionModelIsAux(t *testing.T) {
	ce := catalogEntry("nemotron-3.5-decision-8b-q4")
	if ce == nil || !ce.Decision {
		t.Fatal("catalog entry missing or not marked")
	}
	if !isDecisionName("nemotron-3.5-decision-8b-q4") || !isDecisionName("my-Decision-model") || isDecisionName("qwen3-8b") {
		t.Fatal("name detection")
	}
	if !isAuxName("nemotron-3.5-decision-8b-q4") {
		t.Fatal("a decision model is never a chat model")
	}
}

func TestApplyRoutePick(t *testing.T) {
	th := &routePick{choice: "thread", threadID: "chat_t", title: "Speed test", conf: 0.93}
	owner := "the race job is the slow one"
	// Not sure enough: the chat model's blocks stand.
	low := *th
	low.conf = 0.79
	a, ts, s, note := applyRoutePick(&low, owner, []string{"speed up CI"}, nil, nil)
	if len(a) != 1 || len(ts) != 0 || len(s) != 0 || note != "" {
		t.Fatalf("low confidence changed blocks: %v %v %v %q", a, ts, s, note)
	}
	// A task the chat model started for a message that continues a thread goes to the thread instead.
	a, ts, s, note = applyRoutePick(th, owner, []string{"Make the race job faster"}, nil, nil)
	if len(a) != 0 || len(ts) != 0 || len(s) != 1 || s[0].ref != "chat_t" || s[0].message != owner || !strings.Contains(note, "instead of starting a task") {
		t.Fatalf("task -> thread: %v %v %+v %q", a, ts, s, note)
	}
	// A new thread likewise.
	a, ts, s, note = applyRoutePick(th, owner, nil, []threadBlock{{title: "CI", brief: "Look at the race job"}}, nil)
	if len(s) != 1 || s[0].message != owner || len(ts) != 0 || !strings.Contains(note, "new thread") {
		t.Fatalf("thread -> thread: %v %v %+v %q", a, ts, s, note)
	}
	// Several things started: the chat model's choice stands.
	a, _, s, note = applyRoutePick(th, owner, []string{"t1", "t2"}, nil, nil)
	if len(a) != 2 || len(s) != 0 || note != "" {
		t.Fatalf("several blocks replaced: %v %+v %q", a, s, note)
	}
	// Nothing started: the owner's message is passed on.
	_, _, s, note = applyRoutePick(th, owner, nil, nil, nil)
	if len(s) != 1 || s[0].message != owner || !strings.HasPrefix(note, "Also sent") {
		t.Fatalf("plain answer: %+v %q", s, note)
	}
	// A bare go-ahead says nothing by itself: the chat model's brief goes with it.
	_, _, s, _ = applyRoutePick(th, "yes, do it", []string{"Make the race job faster"}, nil, nil)
	if len(s) != 1 || s[0].message != "yes, do it\n\nMake the race job faster" {
		t.Fatalf("go-ahead: %+v", s)
	}
	// The chat model sent it to a thread: a very sure pick of another thread replaces that, a less sure one or
	// the same thread does not, and neither does any pick when it started something else too.
	other := []toThreadBlock{{ref: "Docs", message: "x"}}
	most := *th
	most.conf = 0.97
	if _, _, s, note = applyRoutePick(&most, owner, nil, nil, other); len(s) != 1 || s[0].ref != "chat_t" || s[0].message != owner || !strings.Contains(note, "instead of another thread") {
		t.Fatalf("wrong thread not replaced: %+v %q", s, note)
	}
	less := *th
	less.conf = 0.85
	if _, _, s, note = applyRoutePick(&less, owner, nil, nil, other); s[0].ref != "Docs" || note != "" {
		t.Fatalf("85%% replaced the chat model's thread: %+v %q", s, note)
	}
	if _, _, s, note = applyRoutePick(&most, owner, nil, nil, []toThreadBlock{{ref: "chat_t", message: "x"}}); s[0].message != "x" || note != "" {
		t.Fatalf("the same thread was rewritten: %+v %q", s, note)
	}
	_, _, s, note = applyRoutePick(th, owner, []string{"t"}, nil, other)
	if len(s) != 1 || s[0].ref != "Docs" || note != "" {
		t.Fatalf("existing send replaced: %+v %q", s, note)
	}
	// "New thread" turns tasks into threads, and leaves threads, sends and plain answers alone.
	nt := &routePick{choice: routeNewThread, conf: 0.9}
	a, ts, _, note = applyRoutePick(nt, "look into why node01 drops off at night", []string{"fix node01"}, nil, nil)
	if len(a) != 0 || len(ts) != 1 || !strings.Contains(ts[0].brief, "fix node01") || !strings.Contains(note, "Opened a thread") {
		t.Fatalf("task -> new thread: %v %+v %q", a, ts, note)
	}
	if _, _, _, note = applyRoutePick(nt, "x", nil, nil, nil); note != "" {
		t.Fatalf("nothing to convert: %q", note)
	}
	// "New task" and "answer here" never add or remove work.
	for _, ch := range []string{routeNewTask, routeAnswerHere} {
		a, ts, s, note = applyRoutePick(&routePick{choice: ch, conf: 0.99}, "x", []string{"t"}, []threadBlock{{title: "y"}}, nil)
		if len(a) != 1 || len(ts) != 1 || len(s) != 0 || note != "" {
			t.Fatalf("%s changed blocks", ch)
		}
	}
}

// End to end: a project chat with two threads, a decision model in the library and on the fake node. The
// chat model writes no block; the decision model is sure the message continues "Speed test", so it is
// passed to that thread. Then an unsure pick changes nothing, and a failing model cools down.
func TestProjectChatRoutingModel(t *testing.T) {
	setThreadReportTimes(t, time.Hour, 0)
	decideCoolUntil.Store(0)
	defer decideCoolUntil.Store(0)
	c, p, main, ths, _ := projectWithThreads(t, "Review the README", "Speed test")
	const dm = "nemotron-3.5-decision-8b-q4"
	c.mu.Lock()
	c.models[dm] = &ModelRec{Name: dm, Status: "ready"}
	c.nodes["n"].Hello = &Hello{Runtime: &RuntimeInfo{Build: "b13560"}, RAMBytes: 32 << 30, Features: []string{"job.decide"}, Models: []ModelInfo{{Name: dm}}}
	c.nodes["n"].LoadPrefs = &ModelLoad{Ctx: 65536} // room for the whole conversation: what a small context leaves out is said in the note
	c.mu.Unlock()
	conf := atomic.Value{}
	conf.Store(0.93)
	var asked atomic.Int32
	f := func(jd JobDispatch) JobResult {
		asked.Add(1)
		var spec DecideSpec
		json.Unmarshal(jd.Spec, &spec)
		if spec.Model != dm || spec.Instructions != routeQuestion || !strings.Contains(spec.State, "race job") {
			return JobResult{Status: "failed", Error: errf("bad_request", false, "bad spec")}
		}
		if conf.Load().(float64) < 0 {
			return JobResult{Status: "failed", Error: errf("internal", true, "boom")}
		}
		pick := ""
		for _, o := range spec.Options {
			if strings.HasPrefix(o.Text, "Speed test") {
				pick = o.Key
			}
		}
		if n := len(spec.Options); n != 5 || spec.Options[n-3].Key != routeNewTask || spec.Options[n-1].Key != routeAnswerHere {
			return JobResult{Status: "failed", Error: errf("bad_request", false, "threads first, then the fixed answers")}
		}
		out, _ := json.Marshal(DecideOutput{Model: dm, Choice: pick, Confidence: conf.Load().(float64)})
		return JobResult{Status: "succeeded", Output: out}
	}
	fakeDecide.Store(&f)
	defer fakeDecide.Store(nil)
	speed := ths[1]
	send := func(text string) ChatMsg {
		m := chatMux(c)
		body, _ := json.Marshal(map[string]any{"text": text})
		main.mu.Lock()
		n := len(main.Messages)
		main.mu.Unlock()
		chatDo(m, "POST", "/api/chats/"+main.ID+"/messages", string(body))
		waitChatIdle(t, main, n+2)
		main.mu.Lock()
		defer main.mu.Unlock()
		return main.Messages[len(main.Messages)-1]
	}
	count := func(th *Chat) int {
		th.mu.Lock()
		defer th.mu.Unlock()
		return len(th.Messages)
	}
	before := count(speed)
	ans := send("the race job is the slow one, about 14 min")
	if !strings.Contains(ans.Note, `"Speed test"`) || !slices.Contains(ans.Threads, speed.ID) || !slices.Contains(ans.SentTo, speed.ID) {
		t.Fatalf("not routed: note %q threads %v", ans.Note, ans.Threads)
	}
	waitChatIdle(t, speed, before+2)
	speed.mu.Lock()
	got := speed.Messages[before]
	speed.mu.Unlock()
	if got.From != threadFrom || got.Text != "the race job is the slow one, about 14 min" {
		t.Fatalf("thread got %+v", got)
	}
	if !c.routeThreadOK(p, main.ID, speed.ID) || c.routeThreadOK(p, main.ID, "chat_gone") {
		t.Fatal("routeThreadOK")
	}
	// A send to the thread the owner's message names stands whatever the pick; its title becomes an id either way.
	sends := []toThreadBlock{{ref: "Speed test", message: "x"}}
	if c.routeSendStands(p, main.ID, "the race job is slow", sends) || sends[0].ref != speed.ID {
		t.Fatalf("an unnamed thread stands, or its id is missing: %+v", sends)
	}
	if !c.routeSendStands(p, main.ID, "tell the speed  test thread that the README is wrong", sends) {
		t.Fatal("the thread the owner named must stand")
	}
	// Unsure: nothing is passed on.
	conf.Store(0.5)
	before = count(speed)
	ans = send("the race job again, slow")
	if ans.Note != "" || len(ans.Threads) != 0 || count(speed) != before {
		t.Fatalf("unsure pick acted: %q %v", ans.Note, ans.Threads)
	}
	// Failing: the answer stands and the model is skipped for a while.
	conf.Store(-1.0)
	ans = send("race job")
	if ans.Note != "" || !decideCooling() {
		t.Fatalf("failure: note %q cooling %v", ans.Note, decideCooling())
	}
	n := asked.Load()
	send("race job once more")
	if asked.Load() != n {
		t.Fatal("asked the model during its cooldown")
	}
}

// The node side against a stand-in llama-server: the request has llama.cpp's /v1/systemone shape, and a
// build without decision support gives a clear error.
func TestDecideOneRequest(t *testing.T) {
	var body map[string]any
	var rawBody []byte
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(404)
			return
		}
		rawBody, _ = io.ReadAll(r.Body)
		json.Unmarshal(rawBody, &body)
		w.WriteHeader(status)
		if status != 200 {
			w.Write([]byte(`{"error":{"message":"model is not a decision model"}}`))
			return
		}
		w.Write([]byte(`{"answers":{"q":{"type":"choice","choice":"b","probabilities":{"a":0.05,"b":0.95},"confidence":0.9}}}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	e := &embedMgr{decide: true, cmd: &exec.Cmd{}, exited: make(chan struct{}), port: port, model: "m", key: "k"}
	spec := DecideSpec{Model: "m", State: "msg", Instructions: "where?", Options: []DecideOption{{Key: "z"}, {Key: "b", Text: "thread b"}, {Key: "a"}}}
	out, ei := e.decideOne(context.Background(), spec)
	if ei != nil || out.Choice != "b" || out.Confidence != 0.9 || out.Model != "m" {
		t.Fatalf("%+v %v", out, ei)
	}
	q := body["questions"].(map[string]any)["q"].(map[string]any)
	crit := q["criteria"].(map[string]any)
	if body["state"] != "msg" || q["type"] != "choice" || q["instructions"] != "where?" || crit["a"] != nil || crit["b"] != "thread b" {
		t.Fatalf("request %v", body)
	}
	if !strings.Contains(string(rawBody), `"criteria":{"z":null,"b":"thread b","a":null}`) {
		t.Fatalf("options must keep their order: %s", rawBody)
	}
	status = 501
	if _, ei = e.decideOne(context.Background(), spec); ei == nil || !strings.Contains(ei.Message, "b13209") {
		t.Fatalf("501: %v", ei)
	}
}

func TestTakeRouteDecision(t *testing.T) {
	t.Cleanup(func() {
		for _, id := range []string{"c1", "c2", "c3", "c4"} {
			routeRuns.Delete(id)
		}
	})
	c := &Controller{}
	pk := &routePick{choice: routeNewThread, conf: 0.9}
	done := make(chan struct{})
	close(done)
	// A pick that is ready is taken even when the answer came long after the wait.
	routeRuns.Store("c1", &routeRun{started: time.Now().Add(-time.Minute), done: done, owner: "hi", pick: pk})
	if got := c.takeRouteDecision("c1", "hi"); got != pk {
		t.Fatal("ready pick dropped")
	}
	if c.takeRouteDecision("c1", "hi") != nil {
		t.Fatal("a pick is taken once")
	}
	// A pick about another message is never used.
	routeRuns.Store("c2", &routeRun{started: time.Now(), done: done, owner: "old", pick: pk})
	if c.takeRouteDecision("c2", "new") != nil {
		t.Fatal("stale pick applied")
	}
	// Not ready and the wait is over: no pick, no waiting.
	routeRuns.Store("c3", &routeRun{started: time.Now().Add(-time.Minute), done: make(chan struct{})})
	t0 := time.Now()
	if c.takeRouteDecision("c3", "x") != nil || time.Since(t0) > time.Second {
		t.Fatal("waited past the deadline")
	}
	// Too old.
	routeRuns.Store("c4", &routeRun{started: time.Now().Add(-time.Hour), done: done, owner: "hi", pick: pk})
	if c.takeRouteDecision("c4", "hi") != nil {
		t.Fatal("old pick applied")
	}
}

// D2-3: the decision server must not start on a node whose memory is already taken.
func TestDecideHasRoom(t *testing.T) {
	const gb = 1 << 30
	m := &ModelRec{Files: []ModelFile{{Bytes: 5 * gb}, {Bytes: 1 * gb}}}
	h := &Hello{RAMBytes: 32 * gb}
	long := 24 * time.Hour
	for _, tc := range []struct {
		name    string
		h       *Hello
		hb      *Heartbeat
		keep    int64
		lastRan time.Duration
		want    bool
	}{
		{"no report yet", h, nil, 0, long, true},
		{"memory not reported", h, &Heartbeat{}, 0, long, true},
		{"plenty free", h, &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: 10 * gb}, 0, long, true},
		{"just fits", h, &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: 25 * gb}, 0, long, true},
		{"just does not fit", h, &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: 25*gb + 1}, 0, long, false},
		{"2 GB free", h, &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: 30 * gb}, 0, long, false},
		{"owner keeps 8 GB free", h, &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: 20 * gb}, 8 * gb, long, false},
		{"already running there", h, &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: 30 * gb}, 0, time.Minute, true},
		{"ran a while ago", h, &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: 30 * gb}, 0, embedIdle, false},
		{"older node without a total", h, &Heartbeat{RAMUsedBytes: 30 * gb}, 0, long, false},
		{"offers a share of the machine", &Hello{RAMBytes: 16 * gb}, &Heartbeat{RAMTotalBytes: 64 * gb, RAMUsedBytes: 20 * gb}, 0, long, true},
	} {
		if got := decideHasRoom(tc.h, tc.hb, m, tc.keep, tc.lastRan); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

// A node whose memory is full for a moment is waited for: the model is not copied to another node for it.
func TestDecideWaitsForTheNodeThatHasTheModel(t *testing.T) {
	const gb = 1 << 30
	c := newShotController("")
	c.dataDir = t.TempDir()
	m := &ModelRec{Name: "nemotron-3.5-decision-8b-q4", Files: []ModelFile{{Bytes: 6 * gb}}}
	add := func(id string, used uint64, models ...ModelInfo) {
		c.nodes[id] = &NodeRec{ID: id, Hello: &Hello{RAMBytes: 32 * gb, Features: []string{"job.decide"}, Runtime: &RuntimeInfo{Build: "b13600"}, Models: models}}
		c.liveLocked(id).hb = &Heartbeat{RAMTotalBytes: 32 * gb, RAMUsedBytes: used}
		c.liveLocked(id).conn = &nodeConn{}
	}
	add("has", 30*gb, ModelInfo{Name: m.Name})
	if _, err := c.auxNode(m, "job.decide"); !errors.Is(err, errDecideNoRoom) {
		t.Errorf("only a full node: %v", err)
	}
	add("other", 2*gb)
	if id, err := c.auxNode(m, "job.decide"); !errors.Is(err, errDecideNoRoom) {
		t.Errorf("picked %q (%v) while the node with the model is full", id, err)
	}
	c.liveLocked("has").decideRan = time.Now()
	if id, err := c.auxNode(m, "job.decide"); id != "has" || err != nil {
		t.Errorf("its server is still up there: %q, %v", id, err)
	}
	c.peekLiveLocked("has").decideRan = time.Time{}
	c.peekLiveLocked("has").hb.RAMUsedBytes = 4 * gb
	if id, err := c.auxNode(m, "job.decide"); id != "has" || err != nil {
		t.Errorf("room again: %q, %v", id, err)
	}
}

func TestDecideNodeOK(t *testing.T) {
	const dm = "nemotron-3.5-decision-8b-q4"
	big := uint64(32) << 30
	for _, tc := range []struct {
		h    *Hello
		want bool
	}{
		{nil, false},
		{&Hello{RAMBytes: big}, false},
		{&Hello{RAMBytes: big, Runtime: &RuntimeInfo{Build: "b13208"}}, false},
		{&Hello{RAMBytes: big, Runtime: &RuntimeInfo{Build: "custom"}}, false},
		{&Hello{RAMBytes: big, Runtime: &RuntimeInfo{Build: "b13209"}}, true},
		{&Hello{RAMBytes: 4 << 30, Runtime: &RuntimeInfo{Build: "b13600"}}, false},
	} {
		if got := decideNodeOK(tc.h, dm); got != tc.want {
			t.Errorf("%+v: got %v", tc.h, got)
		}
	}
}
