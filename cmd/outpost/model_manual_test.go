package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func setManual(c *Controller, name string, on bool) {
	c.mu.Lock()
	c.models[name].LoadManually = &on
	c.mu.Unlock()
}

func TestManualOnlyGuess(t *testing.T) {
	for _, m := range []*ModelRec{
		{Name: "huihui-qwen3-8b-abliterated-v2-q4km"},
		{Name: "ornith", Repo: "OBLITERATUS/Ornith-1.5-9B"},
		{Name: "x", Label: "Qwen3.5 9B Uncensored"},
		{Name: "x", HFFiles: []string{"gemma-4-31B-it-Heretic-Q4_K_M.gguf"}},
		{Name: "x", Files: []ModelFile{{Path: "Foo-abliterated.gguf"}}},
		{Name: "x", SourceURLs: []string{"https://example.com/foo-Uncensored.gguf"}},
	} {
		if !m.manualOnly() {
			t.Errorf("%+v may be loaded by itself", m)
		}
		m.LoadManually = bp(false)
		if m.manualOnly() {
			t.Errorf("%s: a person's choice does not count", m.Name)
		}
	}
	plain := &ModelRec{Name: "hermes-4-70b-q4km", Repo: "unsloth/Hermes-4-70B-GGUF"}
	if plain.manualOnly() {
		t.Error("an ordinary model is manual")
	}
	if plain.LoadManually = bp(true); !plain.manualOnly() {
		t.Error("a person's choice does not count")
	}
	for _, e := range catalogNow() {
		if manualByName(e.ID, e.Label, e.Repo) {
			t.Errorf("catalog model %s goes by the name of an abliterated one", e.ID)
		}
	}
}

// Every automatic choice of a model to load plans it while it may (so the case is real), and not once it is manual.
func TestNothingLoadsAManualModel(t *testing.T) {
	const vis = "my-eyes-q4"
	rig := func(t *testing.T) *Controller {
		c := switchCtl(bigCPU(), "")
		c.settings.Placement, c.settings.PlacementAutoGB, c.dataDir = "", 1000, t.TempDir()
		c.nodes["n"].TaskModels = bp(true)
		var have []ModelInfo
		for _, id := range []string{byNameModel, vis} {
			if id == vis {
				c.models[vis] = &ModelRec{Name: vis, Storage: "controller", Status: "ready", Ctx: 8192, BytesTotal: 3 << 30, HFFiles: []string{"m.gguf", "mmproj-m.gguf"}}
			} else {
				libModel(c, id, false)
			}
			have = append(have, ModelInfo{Name: id, Bytes: c.models[id].BytesTotal})
		}
		c.nodes["n"].Hello.Models = have
		return c
	}
	planned := func(p *chatLoadPlan) string {
		if p == nil {
			return ""
		}
		return p.Model
	}
	for name, tc := range map[string]struct {
		model string
		pick  func(t *testing.T, c *Controller) string
	}{
		"a picture in an Auto chat": {vis, func(t *testing.T, c *Controller) string {
			p, _ := c.planChatLoadWith(needVision, false)
			return planned(p)
		}},
		"a role's own model": {vis, func(t *testing.T, c *Controller) string {
			p, _ := c.planChatLoadFor(needVision, vis, false, false)
			return planned(p)
		}},
		"a role's fallback": {vis, func(t *testing.T, c *Controller) string {
			p, _ := c.planChatLoadFor(needCoding, vis, true, false)
			return planned(p)
		}},
		"a role kept ready": {vis, func(t *testing.T, c *Controller) string {
			c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "demand"}, {Role: roleGeneral, Keep: "demand"}, {Role: roleVision, Keep: "always", Model: vis}}
			got := ""
			c.loadStub = func(_ context.Context, p *chatLoadPlan) error { got = p.Model; return nil }
			c.fillLineup(context.Background())
			return got
		}},
		"a request that names it": {byNameModel, func(t *testing.T, c *Controller) string {
			got := ""
			c.loadStub = func(_ context.Context, p *chatLoadPlan) error { got = p.Model; return nil }
			err := c.ensureModelReady(context.Background(), byNameModel, true)
			if got == "" && (loadErrCode(err) != 404 || !strings.Contains(err.Error(), "Only load manually")) {
				t.Errorf("refused with %v", err)
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.apiLoadableLocked(byNameModel) != (got != "") {
				t.Error("the model list does not say what a request gets")
			}
			return got
		}},
		"a second copy": {byNameModel, func(t *testing.T, c *Controller) string {
			c.mu.Lock()
			defer c.mu.Unlock()
			return planned(c.planCopyLocked(byNameModel, false))
		}},
		"a task that picks models": {byNameModel, func(t *testing.T, c *Controller) string {
			for id := range c.models {
				if id != byNameModel {
					delete(c.models, id)
				}
			}
			c.nodes["n"].Hello.ModelsFreeBytes = 1 // nothing else can be fetched
			swaps, _ := c.taskModelPlan(&Task{ID: "t", Plan: &Plan{Subtasks: []PlanSubtask{{ID: "s1"}}}})
			if len(swaps) == 0 {
				return ""
			}
			return swaps[0].Model
		}},
		"Pick best": {byNameModel, func(t *testing.T, c *Controller) string {
			c.nodes["n"].Hello.ModelsFreeBytes = 1
			c.mu.Lock()
			defer c.mu.Unlock()
			for _, o := range c.bestAllRanked("n") {
				if o.Name == byNameModel {
					return o.Name
				}
			}
			return ""
		}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.pick(t, rig(t)); got != tc.model {
				t.Fatalf("while it may be loaded: %q", got)
			}
			c := rig(t)
			setManual(c, tc.model, true)
			if got := tc.pick(t, c); got == tc.model {
				t.Error("loaded by itself")
			}
		})
	}
	// Set to manual after the load was planned.
	c := rig(t)
	setManual(c, byNameModel, true)
	c.loadStub = func(context.Context, *chatLoadPlan) error { return nil }
	plan := chatLoadPlan{Node: "n", Model: byNameModel}
	if err := c.runChatLoad(context.Background(), &plan); err == nil || !noTurn(err) {
		t.Errorf("a planned load went ahead: %v", err)
	}
	if err := c.loadForTask(context.Background(), "n", byNameModel, "t"); err == nil || !strings.Contains(err.Error(), "Only load manually") {
		t.Errorf("a task's load: %v", err)
	}
	// A person's load is as before.
	plan.byPerson = true
	if err := c.runChatLoad(context.Background(), &plan); err != nil {
		t.Errorf("a person's load: %v", err)
	}
	if p, why := c.planNamedLoad("n", &loadPick{name: byNameModel}); p == nil {
		t.Errorf("load X in a chat: %s", why)
	}
}

// A manual model that is loaded answers when it, or its node, is picked, and never for Auto.
func TestAutoDoesNotUseAManualModel(t *testing.T) {
	ctx := context.Background()
	c, m, _ := byNameMux(t)
	c.mu.Lock()
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: byNameModel, Ctx: 32768}
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: byNameModel, InferenceRdy: true}
	c.mu.Unlock()
	take := func(pref, model string) (string, error) {
		id, err := c.acquireModelNode(ctx, pref, model, chatWait)
		if err == nil {
			c.releaseNode(id)
		}
		return id, err
	}
	if id, err := take("auto", ""); id != "n" {
		t.Fatalf("before: %q %v", id, err)
	}
	setManual(c, byNameModel, true)
	if id, err := take("auto", ""); err == nil || !strings.Contains(err.Error(), byNameModel) || !strings.Contains(err.Error(), "by name") {
		t.Errorf("Auto: %q %v", id, err)
	}
	if id, err := c.acquireChatNode(ctx, "", "auto", nil, errNoVisionChat, chatWait); err == nil {
		t.Errorf("a chat on Auto got %q", id)
	}
	for _, pick := range [][2]string{{"auto", byNameModel}, {"n", ""}, {chatModelPref + byNameModel, ""}} {
		if id, err := take(pick[0], pick[1]); id != "n" {
			t.Errorf("picked %v: %q %v", pick, id, err)
		}
	}
	msgs := `,"messages":[{"role":"user","content":"hi"}]}`
	if r := send(m, "POST", "/v1/chat/completions", `{"model":"`+byNameModel+`"`+msgs, tokHdr); r.Code != 200 {
		t.Errorf("a request by name: %d %s", r.Code, r.Body)
	}
	if r := send(m, "POST", "/v1/chat/completions", `{"model":"auto"`+msgs, tokHdr); r.Code == 200 || !strings.Contains(r.Body.String(), "Only load manually") {
		t.Errorf("a request for auto: %d %s", r.Code, r.Body)
	}
	if p, err := c.autoPlanner(); err == nil {
		t.Errorf("Auto plans on %q", p)
	}
	c.mu.Lock()
	if got := c.advisorCandidatesLocked(); len(got) != 0 {
		t.Errorf("Auto asks for advice: %+v", got)
	}
	c.mu.Unlock()
	if got := c.loadedFallback(); got != "" {
		t.Errorf("the model that answers instead: %q", got)
	}
	// Another model is there: Auto takes that one, although it is the smaller, also in a chat that the manual one answered last.
	c.mu.Lock()
	addNode(c, "n2", "small")
	c.mu.Unlock()
	if id, err := take("", ""); id != "n2" {
		t.Errorf("with another model: %q %v", id, err)
	}
	if p, _ := c.autoPlanner(); p != "node:n2" {
		t.Errorf("Auto plans on %q", p)
	}
	// A busy manual model is no reason to load a copy of it for a request that names no model, nor to wait for it.
	c.mu.Lock()
	c.liveLocked("n2").reserved = 1
	if got := c.busyModelsLocked("", c.began.AddDate(1, 0, 0)); slices.Contains(got, byNameModel) || len(got) != 1 {
		t.Errorf("worth copying: %v", got)
	}
	c.liveLocked("n2").reserved = 0
	c.liveLocked("n2").hb.InferenceRdy = false
	c.liveLocked("n").hb.IdleUnloaded = true
	c.mu.Unlock()
	if id := c.warmTarget("auto", "n"); id != "" {
		t.Errorf("typing in an Auto chat warms %q", id)
	}
	if id := c.warmTarget(chatModelPref+byNameModel, ""); id != "n" {
		t.Errorf("typing in a chat with the model warms %q", id)
	}
}

func TestTasksAndAManualModel(t *testing.T) {
	c, _, _ := byNameMux(t)
	c.dataDir = t.TempDir()
	c.mu.Lock()
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: byNameModel, InferenceRdy: true}
	addNode(c, "n2", "small")
	c.mu.Unlock()
	setManual(c, byNameModel, true)
	auto := &Task{ID: "a", dir: t.TempDir(), Planner: "node:n", AutoPlanner: true, Subtasks: []*SubtaskState{{ID: "s1", Status: "pending", Prefer: "n"}}}
	if w := c.taskWorkers(auto); !slices.Equal(w, []string{"n2"}) {
		t.Errorf("workers of a task on Auto: %v", w)
	}
	if all, one := c.namedWorkers(auto); len(all) != 0 || !slices.Equal(one, []string{"n"}) {
		t.Errorf("a subtask sent to the node: %v %v", all, one)
	}
	// Auto chose the node before somebody loaded the model there: another one plans on.
	if id, err := c.plannerNode(auto, "node:n"); id != "n2" || err != nil || auto.Planner != "node:n2" {
		t.Errorf("planner: %q %v", id, err)
	}
	picked := &Task{ID: "p", dir: t.TempDir(), Planner: "node:n"}
	if w := c.taskWorkers(picked); len(w) != 2 {
		t.Errorf("workers of a task whose planner was picked: %v", w)
	}
	if id, err := c.plannerNode(picked, "node:n"); id != "n" || err != nil {
		t.Errorf("picked planner: %q %v", id, err)
	}
	c.mu.Lock()
	c.liveLocked("n2").conn = nil
	c.mu.Unlock()
	auto.Planner = "node:n"
	if id, err := c.plannerNode(auto, "node:n"); err != errPlannerByHand {
		t.Errorf("no other node: %q %v", id, err)
	}
	// With no other node the planner's call waits, and goes on when one has a model again.
	asked := make(chan string, 1)
	c.inferStub = func(_ context.Context, node string, _ InferenceSpec) (*InferenceOutput, error) {
		asked <- node
		return &InferenceOutput{Text: "ok"}, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.plannerCall(context.Background(), auto, llmRequest{User: "hi", MaxTokens: 100})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the planner's call did not wait: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	c.mu.Lock()
	c.liveLocked("n2").conn = c.peekLiveLocked("n").conn
	c.mu.Unlock()
	c.nodeWake.fire()
	if err := <-done; err != nil || <-asked != "n2" {
		t.Errorf("after the wait: %v", err)
	}
	// Somebody loads the model on a node where a subtask is under way: the subtask goes elsewhere.
	other := &Task{ID: "o", dir: t.TempDir(), Planner: "claude"}
	if _, err := c.nodeCall(context.Background(), other, "n", llmRequest{User: "hi", MaxTokens: 100}, false); err == nil || !isNodeProblem(err) {
		t.Errorf("a subtask's call: %v", err)
	}
	other.Subtasks = []*SubtaskState{{ID: "s1", Status: "running", Prefer: "n"}}
	if _, err := c.nodeCall(context.Background(), other, "n", llmRequest{User: "hi", MaxTokens: 100}, false); err != nil {
		t.Errorf("a subtask sent there: %v", err)
	}
}

// After a restart of the controller a sleeping node is known only by its saved load settings.
func TestAManualModelsNodeSleepsOn(t *testing.T) {
	c, _, _ := byNameMux(t)
	now := time.Now()
	c.mu.Lock()
	c.nodes["n"].LoadPrefs, c.nodes["n"].AsleepSince = &ModelLoad{Name: byNameModel}, &now
	c.liveLocked("n").conn, c.liveLocked("n").hb = nil, nil
	byHand := func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.nodeByHandLocked("n") }
	c.mu.Unlock()
	if byHand() {
		t.Error("an ordinary model")
	}
	setManual(c, byNameModel, true)
	if !byHand() {
		t.Error("not known while it sleeps")
	}
	if c.wakeSleepersFor("auto", c.autoWant("auto", nil)) {
		t.Error("woken for Auto")
	}
}

func TestModelManualRoute(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir()
	libModel(c, byNameModel, false)
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: byNameModel}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/models/{name}/manual", c.handleModelManual)
	post := func(name, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/models/"+name+"/manual", strings.NewReader(body)))
		return rec
	}
	if post("nope", `{"manual":true}`).Code != 404 || post(byNameModel, `{}`).Code != 400 {
		t.Error("bad input accepted")
	}
	if r := post(byNameModel, `{"manual":true}`); r.Code != 200 || !strings.Contains(r.Body.String(), "Coding role") || !c.isManualOnly(byNameModel) {
		t.Errorf("on: %d %s", r.Code, r.Body)
	}
	if why := c.badRoleModelLocked([]RoleCfg{{Role: roleGeneral, Model: byNameModel}}); !strings.Contains(why, "Only load manually") {
		t.Errorf("a role takes it: %q", why)
	}
	if why := c.badRoleModelLocked([]RoleCfg{{Role: roleGeneral, Fallbacks: []string{byNameModel}}}); !strings.Contains(why, "Only load manually") {
		t.Errorf("a role takes it as a fallback: %q", why)
	}
	if r := post(byNameModel, `{"manual":false}`); r.Code != 200 || c.isManualOnly(byNameModel) {
		t.Errorf("off: %d %s", r.Code, r.Body)
	}
}
