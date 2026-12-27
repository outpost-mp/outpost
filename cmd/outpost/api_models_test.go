package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const byNameModel = "qwen2.5-coder-3b-q4km"

// byNameMux is compatMux with every API's routes, a node that may load models, and one library model on its disk.
// Loads go to c.loadStub, which marks the model loaded; the counter says how many there were.
func byNameMux(t *testing.T) (*Controller, *http.ServeMux, *atomic.Int32) {
	c, _, _, _ := compatMux(t)
	var loads atomic.Int32
	c.mu.Lock()
	c.nodes["n"].Hello = bigCPU()
	c.nodes["n"].Hello.Models = []ModelInfo{{Name: byNameModel, Bytes: catalogEntry(byNameModel).Bytes}}
	libModel(c, byNameModel, false)
	c.mu.Unlock()
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error {
		loads.Add(1)
		c.mu.Lock()
		c.liveLocked(p.Node).hb = &Heartbeat{LoadedModel: p.Model, InferenceRdy: true}
		c.mu.Unlock()
		return nil
	}
	m := http.NewServeMux()
	c.openAIRoutes(m) // includes the Anthropic and Ollama routes
	return c, m, &loads
}

var tokHdr = map[string]string{"Authorization": "Bearer tok"}

func TestEveryAPILoadsAModelByName(t *testing.T) {
	msgs := `"messages":[{"role":"user","content":"hi"}]`
	for path, body := range map[string]string{
		"/v1/chat/completions":   `{"model":"NAME",` + msgs + `}`,
		"/v1/responses":          `{"model":"NAME","input":"hi"}`,
		"/v1/messages":           `{"model":"NAME","max_tokens":20,` + msgs + `}`,
		"/anthropic/v1/messages": `{"model":"NAME","max_tokens":20,"stream":true,` + msgs + `}`,
		"/ollama/api/chat":       `{"model":"NAME:latest",` + msgs + `}`,
		"/ollama/api/generate":   `{"model":"NAME","prompt":"hi","stream":false}`,
	} {
		t.Run(path, func(t *testing.T) {
			_, m, loads := byNameMux(t)
			rec := send(m, "POST", path, strings.ReplaceAll(body, "NAME", byNameModel), tokHdr)
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), ": hi") || loads.Load() != 1 {
				t.Fatalf("%d, %d loads: %s", rec.Code, loads.Load(), rec.Body)
			}
			// Loaded now: the next request does not load again.
			if rec := send(m, "POST", path, strings.ReplaceAll(body, "NAME", byNameModel), tokHdr); rec.Code != 200 || loads.Load() != 1 {
				t.Fatalf("second: %d, %d loads", rec.Code, loads.Load())
			}
			if rec := send(m, "POST", path, strings.ReplaceAll(body, "NAME", "nope"), tokHdr); rec.Code != 404 {
				t.Fatalf("unknown model: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestModelListsOfferTheLibrary(t *testing.T) {
	c, m, _ := byNameMux(t)
	libModel(c, "nomic-embed-text-v1.5-q8", false)
	get := func(path string) string {
		rec := send(m, "GET", path, "", tokHdr)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	var v1 struct {
		Data []struct {
			ID     string
			Loaded *bool
		}
	}
	json.Unmarshal([]byte(get("/v1/models")), &v1)
	got := map[string]*bool{}
	for _, d := range v1.Data {
		got[d.ID] = d.Loaded
	}
	if got["m"] == nil || !*got["m"] || got[byNameModel] == nil || *got[byNameModel] {
		t.Fatalf("/v1/models: %+v", v1.Data)
	}
	if s := get("/v1/models/" + byNameModel); !strings.Contains(s, byNameModel) {
		t.Fatalf("one model: %s", s)
	}
	// The Anthropic API has no embeddings; the Ollama one has, and lists their models as Ollama does.
	for p, embeds := range map[string]bool{"/anthropic/v1/models": false, "/ollama/api/tags": true} {
		if s := get(p); !strings.Contains(s, byNameModel) || !strings.Contains(s, `"auto"`) || strings.Contains(s, "nomic") != embeds {
			t.Fatalf("%s: %s", p, s)
		}
	}
	if s := get("/ollama/api/ps"); strings.Contains(s, byNameModel) || !strings.Contains(s, `"m"`) {
		t.Fatalf("ps must list only loaded models: %s", s)
	}
	if rec := send(m, "POST", "/ollama/api/show", `{"model":"`+byNameModel+`"}`, tokHdr); rec.Code != 200 {
		t.Fatalf("show: %d", rec.Code)
	}
	// What a request could not load is not offered.
	hidden := func(name string) {
		t.Helper()
		if s := get("/ollama/api/tags"); strings.Contains(s, byNameModel) {
			t.Fatalf("%s: still listed: %s", name, s)
		}
	}
	c.settings.Placement = placeAsk
	hidden("ask first")
	c.settings.Placement = ""
	c.nodes["n"].setModelControl("manual")
	hidden("manual node")
	c.nodes["n"].ChatSwitch = bp(true)
	c.nodes["n"].Hello.RAMBytes = 1 * tgb
	hidden("does not fit")
}

func TestOllamaLoadOnlyRequest(t *testing.T) {
	_, m, loads := byNameMux(t)
	// keep_alive 0 asks to unload: it must not load anything.
	rec := send(m, "POST", "/ollama/api/generate", `{"model":"`+byNameModel+`","keep_alive":0}`, tokHdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"unload"`) || loads.Load() != 0 {
		t.Fatalf("unload: %d %s, %d loads", rec.Code, rec.Body, loads.Load())
	}
	rec = send(m, "POST", "/ollama/api/chat", `{"model":"`+byNameModel+`","messages":[],"keep_alive":"5m"}`, tokHdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"done_reason":"load"`) || loads.Load() != 1 {
		t.Fatalf("load: %d %s, %d loads", rec.Code, rec.Body, loads.Load())
	}
	if rec := send(m, "POST", "/ollama/api/generate", `{"model":"nope"}`, tokHdr); rec.Code != 404 {
		t.Fatalf("unknown: %d", rec.Code)
	}
}

func TestLoadByNameRefusals(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		change func(c *Controller)
		code   int
		say    string
	}{
		"busy":          {func(c *Controller) { c.liveLocked("n").reserved = 1 }, 503, "busy"},
		"paused":        {func(c *Controller) { c.peekLiveLocked("n").hb.Paused = true }, 503, "paused"},
		"game running":  {func(c *Controller) { c.peekLiveLocked("n").hb.GPUYielding = true }, 503, "a game"},
		"claimed":       {func(c *Controller) { c.apiLoads = map[string]*apiLoad{"other": {node: "n"}} }, 503, "busy"},
		"chat loading":  {func(c *Controller) { setPlacing(c, map[string]*placing{"n": {model: "other"}}) }, 503, "busy"},
		"just switched": {func(c *Controller) { c.chatSw.noteSwitch("n") }, 503, "minutes ago"},
		"manual":        {func(c *Controller) { c.nodes["n"].setModelControl("manual") }, 404, "change its model"},
		"ask first":     {func(c *Controller) { c.settings.Placement = placeAsk }, 404, "Placement"},
		"too big":       {func(c *Controller) { c.nodes["n"].Hello.RAMBytes = 1 * tgb }, 404, "fit"},
		"downloading":   {func(c *Controller) { c.models[byNameModel].Status = "downloading" }, 503, "still being added"},
		"over the limit": {func(c *Controller) {
			c.settings.PlacementAutoGB = 1
			c.nodes["n"].Hello.Models = nil
		}, 404, "limit"},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, loads := byNameMux(t)
			tc.change(c)
			err := c.ensureModelReady(ctx, byNameModel, true)
			if err == nil || loadErrCode(err) != tc.code || !strings.Contains(err.Error(), tc.say) || loads.Load() != 0 {
				t.Fatalf("got %v (%d), %d loads", err, loadErrCode(err), loads.Load())
			}
		})
	}
}

// Only an admin's request may remove models from a node's disk to make room, as in chat.
func TestLoadByNameRemovalsNeedAnAdmin(t *testing.T) {
	c, _, loads := byNameMux(t)
	big := "qwen2.5-coder-7b-q4km"
	libModel(c, big, false)
	h := c.nodes["n"].Hello
	h.Models = []ModelInfo{{Name: big, Bytes: catalogEntry(big).Bytes}, {Name: "qwen2.5-coder-14b-q4km", Bytes: 9 << 30}}
	libModel(c, "qwen2.5-coder-14b-q4km", false)
	h.ModelsFreeBytes = 1 << 20
	if err := c.ensureModelReady(context.Background(), byNameModel, false); err == nil || loadErrCode(err) != 404 || !strings.Contains(err.Error(), "admin") || loads.Load() != 0 {
		t.Fatalf("a person's request: %v, %d loads", err, loads.Load())
	}
	if err := c.ensureModelReady(context.Background(), byNameModel, true); err != nil || loads.Load() != 1 {
		t.Fatalf("an admin's request: %v, %d loads", err, loads.Load())
	}
}

// Requests for one model share one load even with two idle nodes, and it survives the client that started it.
func TestLoadByNameIsSharedAndOutlivesTheClient(t *testing.T) {
	c, _, loads := byNameMux(t)
	c.mu.Lock()
	c.nodes["n2"] = &NodeRec{ID: "n2", Name: "second", Hello: c.nodes["n"].Hello}
	c.liveLocked("n2").conn = c.peekLiveLocked("n").conn
	c.liveLocked("n2").hb = &Heartbeat{LoadedModel: "", InferenceRdy: false}
	c.mu.Unlock()
	mark := c.loadStub
	started, release := make(chan string, 4), make(chan struct{})
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error {
		started <- p.Node
		<-release
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return mark(ctx, p)
	}
	first, cancel := context.WithCancel(context.Background())
	gone := make(chan error, 1)
	go func() { gone <- c.ensureModelReady(first, byNameModel, true) }()
	if n := <-started; n != "n2" {
		t.Errorf("loaded on %s: the empty node should go before one with a model", n)
	}
	// A second request waits for that load instead of starting a copy on the other node.
	short, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	if err := c.ensureModelReady(short, byNameModel, true); !errors.Is(err, context.DeadlineExceeded) || len(started) != 0 {
		t.Fatalf("second request: %v, %d more loads started", err, len(started))
	}
	second := make(chan error, 1)
	go func() { second <- c.ensureModelReady(context.Background(), byNameModel, false) }()
	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the client that left got %v", err)
	}
	c.mu.Lock()
	load := c.apiLoads[byNameModel]
	c.mu.Unlock()
	close(release)
	if err := <-second; err != nil || loads.Load() != 1 || len(started) != 0 {
		t.Fatalf("second request: %v, %d loads, %d more started", err, loads.Load(), len(started))
	}
	<-load.done // the second request may see the model loaded a moment before the load is over
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.apiLoads) != 0 {
		t.Fatal("the load is still recorded")
	}
}

// A load started elsewhere (the web UI, a chat, a task) is waited for, not doubled.
func TestLoadByNameWaitsForAnotherLoad(t *testing.T) {
	c, _, loads := byNameMux(t)
	p := newPipeline(func() {})
	c.mu.Lock()
	c.pipelines["n"] = p
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: byNameModel}
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: byNameModel} // named by the heartbeat before it is ready
	c.mu.Unlock()
	got := make(chan error, 1)
	go func() { got <- c.ensureModelReady(context.Background(), byNameModel, true) }()
	select {
	case err := <-got:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	c.endPipeline("n", p)
	if err := <-got; err != nil || loads.Load() != 0 {
		t.Fatalf("%v, %d loads", err, loads.Load())
	}
}

// An offline node's last heartbeat still names its model; that must not stop another node from loading it.
func TestLoadByNameIgnoresAnOfflineHolder(t *testing.T) {
	c, _, loads := byNameMux(t)
	c.mu.Lock()
	c.nodes["dead"] = &NodeRec{ID: "dead", Name: "dead"}
	c.liveLocked("dead").hb = &Heartbeat{LoadedModel: byNameModel, InferenceRdy: true}
	c.mu.Unlock()
	if err := c.ensureModelReady(context.Background(), byNameModel, true); err != nil || loads.Load() != 1 {
		t.Fatalf("%v, %d loads", err, loads.Load())
	}
}

// Clients retry server errors by themselves: a load that failed is not started again right away.
func TestLoadByNameFailureIsNotRepeatedAtOnce(t *testing.T) {
	c, m, _ := byNameMux(t)
	mark, tries := c.loadStub, 0
	c.loadStub = func(context.Context, *chatLoadPlan) error { tries++; return errors.New("out of memory") }
	body := `{"model":"` + byNameModel + `","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`
	for range 2 {
		if rec := send(m, "POST", "/v1/messages", body, tokHdr); rec.Code != 500 || !strings.Contains(rec.Body.String(), "out of memory") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if tries != 1 {
		t.Fatalf("tried %d times", tries)
	}
	c.mu.Lock()
	c.apiFails[byNameModel] = apiFail{errors.New("old"), time.Now().Add(-time.Second)}
	c.loadStub = mark
	c.mu.Unlock()
	if rec := send(m, "POST", "/v1/messages", body, tokHdr); rec.Code != 200 {
		t.Fatalf("after the wait: %d %s", rec.Code, rec.Body)
	}
}

// A chat's switch holds its node from the plan on, before its pipeline exists.
func TestLoadByNameWaitsForAChatSwitch(t *testing.T) {
	c, _, _ := byNameMux(t)
	started, release := make(chan struct{}), make(chan struct{})
	mark := c.loadStub
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { close(started); <-release; return mark(ctx, p) }
	chat := make(chan error, 1)
	go func() {
		chat <- c.runChatLoad(context.Background(), &chatLoadPlan{Node: "n", Model: byNameModel})
	}()
	<-started
	short, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	if err := c.ensureModelReady(short, byNameModel, true); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("did not wait for the chat: %v", err)
	}
	if err := c.runChatLoad(context.Background(), &chatLoadPlan{Node: "n", Model: "other"}); err == nil {
		t.Fatal("two loads on one node")
	}
	if p, _ := c.planChatLoadFor("", byNameModel, true, false); p != nil {
		t.Fatalf("a chat planned on a claimed node: %+v", p)
	}
	close(release)
	if err := <-chat; err != nil {
		t.Fatal(err)
	}
	if err := c.ensureModelReady(context.Background(), byNameModel, true); err != nil {
		t.Fatal(err)
	}
}

// A token limited to the APIs never removes models, even an admin's.
func TestAPIMayRemove(t *testing.T) {
	c, _, _ := byNameMux(t)
	c.users = []*User{{ID: adminID, Role: roleAdmin}, {ID: "bob", Role: roleUser}}
	c.apiTokens = []apiToken{{Hash: hashAPIToken("chat"), Scope: "chat"}, {Hash: hashAPIToken("full")}, {Hash: hashAPIToken("bob"), Owner: "bob"}}
	for tok, want := range map[string]bool{"chat": false, "full": true, "bob": false, "none": false} {
		r, _ := http.NewRequest("POST", "/v1/messages", nil)
		r.Header.Set("X-Api-Key", tok)
		if got := c.apiMayRemove(r); got != want {
			t.Errorf("%s token: %v", tok, got)
		}
	}
}

func TestMCPAskLoadsAModelByName(t *testing.T) {
	c, _, loads := byNameMux(t)
	txt, isErr := c.mcpTool(context.Background(), "ask_local_model", map[string]any{"prompt": "hi", "model": byNameModel})
	if isErr || !strings.HasPrefix(txt, "echo: hi") || loads.Load() != 1 {
		t.Fatalf("%q, %d loads", txt, loads.Load())
	}
}

// Two nodes can load the model and on one of them it always fails: the other one gets the next request. A node where it
// failed is still used when it is the only one.
func TestAModelThatFailedOnOneNodeIsLoadedOnAnother(t *testing.T) {
	c, m, _ := byNameMux(t)
	mark := c.loadStub
	c.mu.Lock()
	addNode(c, "a", "") // comes before "n", which answers
	c.liveLocked("n").hb = &Heartbeat{}
	c.mu.Unlock()
	var tried []string
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error {
		tried = append(tried, p.Node)
		if p.Node == "a" {
			return errors.New("out of memory")
		}
		return mark(ctx, p)
	}
	ask := func(want int) {
		t.Helper()
		rec := send(m, "POST", "/v1/chat/completions", `{"model":"`+byNameModel+`","messages":[{"role":"user","content":"hi"}]}`, tokHdr)
		if rec.Code != want {
			t.Fatalf("%d %s, tried %v", rec.Code, rec.Body, tried)
		}
		c.mu.Lock()
		delete(c.apiFails, byNameModel) // the two minutes pass
		c.mu.Unlock()
	}
	ask(502)
	c.mu.Lock()
	conn := c.peekLiveLocked("n").conn
	c.liveLocked("n").conn = nil
	c.mu.Unlock()
	ask(502) // nothing else is there
	c.mu.Lock()
	c.liveLocked("n").conn = conn
	c.mu.Unlock()
	ask(200)
	if got := strings.Join(tried, " "); got != "a a n" {
		t.Errorf("nodes tried: %s", got)
	}
}

// Right after a controller start a named model may still come with a node that has not connected yet: the request waits
// for it, and has the model loaded elsewhere when that node stays away.
func TestNamedModelRightAfterAControllerStart(t *testing.T) {
	for _, comes := range []bool{true, false} {
		c, _, loads := byNameMux(t)
		c.mu.Lock()
		c.nodes["late"] = &NodeRec{ID: "late", Name: "late", LoadPrefs: &ModelLoad{Name: byNameModel}}
		c.began = time.Now().Add(time.Second - nodesBackWait) // a second left
		c.mu.Unlock()
		if comes {
			time.AfterFunc(200*time.Millisecond, func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				l := c.liveLocked("late")
				l.conn, l.hb, l.lastSeen = &nodeConn{since: time.Now()}, &Heartbeat{LoadedModel: byNameModel, InferenceRdy: true}, time.Now()
			})
		}
		want := int32(1)
		if comes {
			want = 0
		}
		if err := c.ensureModelReady(t.Context(), byNameModel, false); err != nil || int32(loads.Load()) != want {
			t.Errorf("the node comes %v: %v, %d loads, want %d", comes, err, loads.Load(), want)
		}
	}
}

// A node that fell asleep before the controller started still serves its model: the request wakes it.
func TestNamedModelOfASleepingNodeAfterAControllerStart(t *testing.T) {
	for _, ago := range []time.Duration{time.Second, time.Hour} {
		c, _, loads := byNameMux(t)
		since := time.Now().Add(-2 * time.Hour)
		c.mu.Lock()
		c.nodes["asleep"] = &NodeRec{ID: "asleep", Name: "asleep", AsleepSince: &since, LoadPrefs: &ModelLoad{Name: byNameModel}}
		c.began = time.Now().Add(-ago)
		c.mu.Unlock()
		if err := c.ensureModelReady(t.Context(), byNameModel, false); err != nil || loads.Load() != 0 {
			t.Errorf("started %v ago: %v, %d loads, want none", ago, err, loads.Load())
		}
	}
}

func TestBetterNamedPlanAfterAFailure(t *testing.T) {
	at := time.Now()
	disk, failed, later := &chatLoadPlan{Node: "a"}, &chatLoadPlan{Node: "a", failed: at}, &chatLoadPlan{Node: "a", failed: at.Add(time.Minute)}
	for _, tc := range []struct {
		what string
		a, b *chatLoadPlan
	}{
		{"a download on a node where it did not fail", &chatLoadPlan{Node: "b", class: 1}, failed},
		{"the node where it failed longer ago", &chatLoadPlan{Node: "b", failed: at}, later},
		{"no removals because of a failure", failed, &chatLoadPlan{Node: "b", class: 2}},
		{"on disk before a download", disk, &chatLoadPlan{Node: "b", class: 1}},
	} {
		if !betterNamedPlan(tc.a, tc.b) || betterNamedPlan(tc.b, tc.a) {
			t.Error(tc.what)
		}
	}
}

// The names that mean "any model" also with the suffix that Ollama apps add.
func TestAutoWithLatestSuffix(t *testing.T) {
	_, m, _ := byNameMux(t)
	for _, name := range []string{"auto", "auto:latest", "outpost:latest"} {
		if rec := send(m, "POST", "/ollama/api/chat", `{"model":"`+name+`","stream":false,"messages":[{"role":"user","content":"hi"}]}`, tokHdr); rec.Code != 200 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

func TestToolInputKeepsTheModelsText(t *testing.T) {
	for in, want := range map[string]string{`{"id":1234567890123456789}`: `{"id":1234567890123456789}`, `[1]`: "{}", `null`: "{}", `{"a":`: "{}", "": "{}"} {
		if got := string(antToolInput(in)); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
}

// A picture in a tool's output is named in the text the model gets, on both APIs that can carry one.
func TestPictureInToolOutputIsMentioned(t *testing.T) {
	var r respRequest
	var a antRequest
	if err := json.Unmarshal([]byte(`{"input":[{"role":"user","content":"look"},{"type":"function_call","call_id":"c1","name":"view","arguments":"{}"},
		{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"shot"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}]}`), &r); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"messages":[{"role":"user","content":"look"},{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"view","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text","text":"shot"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}]}`), &a); err != nil {
		t.Fatal(err)
	}
	rs, _, err := r.spec()
	as, err2 := a.spec()
	if err != nil || err2 != nil {
		t.Fatal(err, err2)
	}
	for api, spec := range map[string]InferenceSpec{"responses": rs, "anthropic": as} {
		if m := spec.Messages[len(spec.Messages)-1]; m.Role != "tool" || m.ToolCallID != "c1" || m.Content != "shot\n"+toolImageNote {
			t.Errorf("%s: %+v", api, m)
		}
	}
}

// A tool that needs a large context (Hermes asks for 64,000) reads context_length before it sends anything, so a
// model that is not loaded says what a request would get it loaded with.
func TestV1ModelsGivesContextOfUnloadedModels(t *testing.T) {
	c, m, _ := byNameMux(t)
	c.mu.Lock()
	c.models[byNameModel].Ctx = 8192
	c.mu.Unlock()
	ctxOf := func() int {
		var v struct {
			Data []struct {
				ID  string `json:"id"`
				Ctx int    `json:"context_length"`
			}
		}
		json.Unmarshal(send(m, "GET", "/v1/models", "", tokHdr).Body.Bytes(), &v)
		for _, d := range v.Data {
			if d.ID == byNameModel {
				return d.Ctx
			}
		}
		return -1
	}
	if n := ctxOf(); n != 8192 {
		t.Fatalf("library context: %d", n)
	}
	c.mu.Lock() // lent to a request for another model: it comes back with the context it ran with
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: "other", Loan: &TaskLoan{Prev: &ModelLoad{Name: byNameModel, Ctx: 65536}}}
	c.mu.Unlock()
	if n := ctxOf(); n != 65536 {
		t.Fatalf("lent out: %d", n)
	}
}
