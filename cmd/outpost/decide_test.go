package main

import (
	"context"
	"encoding/json"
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
	opts := map[string]string{"a": "first", "b": ""}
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
	ok := DecideSpec{Model: "m", State: "s", Instructions: "q", Options: map[string]string{"a": "", "b": "x"}}
	if bad := checkDecideSpec(ok); bad != "" {
		t.Fatal(bad)
	}
	many := map[string]string{}
	for i := 0; i < 40; i++ {
		many[strings.Repeat("o", i+1)] = ""
	}
	for _, s := range []DecideSpec{
		{State: "s", Instructions: "q", Options: ok.Options},
		{Model: "m", Instructions: "q", Options: ok.Options},
		{Model: "m", State: "s", Options: ok.Options},
		{Model: "m", State: "s", Instructions: "q", Options: map[string]string{"a": ""}},
		{Model: "m", State: "s", Instructions: "q", Options: many},
		{Model: "m", State: "s", Instructions: "q", Options: map[string]string{"a": "", " ": ""}},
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
	if len(a) != 0 || len(ts) != 0 || len(s) != 1 || s[0].ref != "chat_t" || s[0].message != "Make the race job faster" || !strings.Contains(note, "instead of starting 1 task") {
		t.Fatalf("task -> thread: %v %v %+v %q", a, ts, s, note)
	}
	// A new thread likewise, with its brief.
	a, ts, s, note = applyRoutePick(th, owner, nil, []threadBlock{{title: "CI", brief: "Look at the race job"}}, nil)
	if len(s) != 1 || s[0].message != "Look at the race job" || len(ts) != 0 || !strings.Contains(note, "new thread") {
		t.Fatalf("thread -> thread: %v %v %+v %q", a, ts, s, note)
	}
	// Nothing started: the owner's message is passed on.
	_, _, s, note = applyRoutePick(th, owner, nil, nil, nil)
	if len(s) != 1 || s[0].message != owner || !strings.HasPrefix(note, "Also sent") {
		t.Fatalf("plain answer: %+v %q", s, note)
	}
	// The chat model already wrote a [to thread] block: its choice stands, even for another thread.
	other := []toThreadBlock{{ref: "Docs", message: "x"}}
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
	old := threadReportWindow
	threadReportWindow = time.Hour
	defer func() { threadReportWindow = old }()
	decideCoolUntil.Store(0)
	defer decideCoolUntil.Store(0)
	c, _, main, ths, _ := projectWithThreads(t, "Review the README", "Speed test")
	const dm = "nemotron-3.5-decision-8b-q4"
	c.mu.Lock()
	c.models[dm] = &ModelRec{Name: dm, Status: "ready"}
	c.nodes["n"].Hello = &Hello{Runtime: &RuntimeInfo{}, Features: []string{"job.decide"}, Models: []ModelInfo{{Name: dm}}}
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
		for k, v := range spec.Options {
			if strings.HasPrefix(v, "Speed test") {
				pick = k
			}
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
	if !strings.Contains(ans.Note, `"Speed test"`) || !slices.Contains(ans.Threads, speed.ID) {
		t.Fatalf("not routed: note %q threads %v", ans.Note, ans.Threads)
	}
	waitChatIdle(t, speed, before+2)
	speed.mu.Lock()
	got := speed.Messages[before]
	speed.mu.Unlock()
	if got.From != threadFrom || got.Text != "the race job is the slow one, about 14 min" {
		t.Fatalf("thread got %+v", got)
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
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(404)
			return
		}
		json.NewDecoder(r.Body).Decode(&body)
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
	spec := DecideSpec{Model: "m", State: "msg", Instructions: "where?", Options: map[string]string{"a": "", "b": "thread b"}}
	out, ei := e.decideOne(context.Background(), spec)
	if ei != nil || out.Choice != "b" || out.Confidence != 0.9 || out.Model != "m" {
		t.Fatalf("%+v %v", out, ei)
	}
	q := body["questions"].(map[string]any)["q"].(map[string]any)
	crit := q["criteria"].(map[string]any)
	if body["state"] != "msg" || q["type"] != "choice" || q["instructions"] != "where?" || crit["a"] != nil || crit["b"] != "thread b" {
		t.Fatalf("request %v", body)
	}
	status = 501
	if _, ei = e.decideOne(context.Background(), spec); ei == nil || !strings.Contains(ei.Message, "b13209") {
		t.Fatalf("501: %v", ei)
	}
}
