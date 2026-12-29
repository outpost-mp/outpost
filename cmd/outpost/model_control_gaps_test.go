package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests for the controller's side of tuning, vLLM and llama.cpp trials that mutation testing (testing/mutate)
// showed were missing. playNode (model_load_gaps_test.go) plays the node.

// askNodeRoute runs a handler as the web UI does, with {id} and {engine} filled in.
func askNodeRoute(h http.HandlerFunc, method, id, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	r.SetPathValue("id", id)
	r.SetPathValue("engine", engineVLLM)
	h(w, r)
	return w
}

func wantReply(t *testing.T, what string, w *httptest.ResponseRecorder, code int, text string) {
	t.Helper()
	if w.Code != code || !strings.Contains(w.Body.String(), text) {
		t.Errorf("%s: %d %s, want %d %q", what, w.Code, strings.TrimSpace(w.Body.String()), code, text)
	}
}

// tuneFixture: node "a" holds model "m" and answers a tuning run with what is sent on answers.
func tuneFixture(t *testing.T) (*Controller, *loadNode, chan AskAnswer) {
	t.Helper()
	c, g := loadFixture(t)
	g.hello(func(h *Hello) {
		h.Models = []ModelInfo{{Name: "m"}}
		h.Features = append(h.Features, "node.ask", "model.tune")
	})
	c.liveLocked("a").hb = &Heartbeat{}
	clearReserved(c)
	answers := make(chan AskAnswer, 1)
	g.answer["node.ask"] = func(b json.RawMessage) {
		var q AskRequest
		json.Unmarshal(b, &q)
		go func() {
			a := <-answers
			a.Req = q.Req
			body, _ := json.Marshal(a)
			c.deliverAnswer("a", body)
		}()
	}
	return c, g, answers
}

func tuneShown(t *testing.T, c *Controller) *tuneRun {
	t.Helper()
	var v struct{ Run *tuneRun }
	w := askNodeRoute(c.handleGetTune, "GET", "a", "")
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("%v in %s", err, w.Body)
	}
	return v.Run
}

func tuneEnds(t *testing.T, c *Controller) *tuneRun {
	t.Helper()
	waitFor(t, func() bool { // the node is free again a moment after the run ends
		c.mu.Lock()
		defer c.mu.Unlock()
		return !c.nodes["a"].Benching
	})
	run := tuneShown(t, c)
	if run == nil || run.Ended == nil {
		t.Fatalf("no end on %+v", run)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("a").reserved != 0 {
		t.Error("the node is still held back from other work")
	}
	return run
}

func tuned(res TuneResult) AskAnswer {
	b, _ := json.Marshal(res)
	return AskAnswer{Data: b}
}

// A tuning run holds the node, keeps the context the model is used with, and saves its result as a profile.
func TestTuneSavesAProfile(t *testing.T) {
	c, g, answers := tuneFixture(t)
	if tuneShown(t, c) != nil {
		t.Error("a run is shown before there was one")
	}
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "m", Ctx: 32768}
	wantReply(t, "start", askNodeRoute(c.handleStartTune, "POST", "a", `{"model":"m"}`), 202, "ok")
	c.mu.Lock()
	held, benching := c.peekLiveLocked("a").reserved, c.nodes["a"].Benching
	c.mu.Unlock()
	if held != exclusive || !benching {
		t.Errorf("the node is not held: reserved %d, benching %v", held, benching)
	}
	if run := tuneShown(t, c); run == nil || run.State != "running" || run.Model != "m" {
		t.Errorf("shown while it runs: %+v", run)
	}
	wantReply(t, "a second start", askNodeRoute(c.handleStartTune, "POST", "a", `{"model":"m"}`), 409, "already going")
	waitFor(t, func() bool { return len(g.told()) > 0 })
	var q AskRequest
	g.body(t, "node.ask", &q)
	if q.Kind != "model.tune" || string(q.Args) != `{"model":"m","ctx":32768}` {
		t.Errorf("asked %s %s", q.Kind, q.Args)
	}
	wantReply(t, "stop", askNodeRoute(c.handleCancelTune, "POST", "a", ""), 202, "ok")
	waitFor(t, func() bool { l := g.told(); return l[len(l)-1] == "tune.cancel" })

	answers <- tuned(TuneResult{Model: "m", Improved: true, Slots: 2, Load: ModelLoad{Name: "something else", Parallel: 2, FlashAttn: "on"}})
	run := tuneEnds(t, c)
	if run.State != "done" || run.Saved != "Tuned: m" || run.Note != "" || run.Result == nil {
		t.Errorf("%+v", run)
	}
	want := []LoadProfile{{Name: "Tuned: m", Load: ModelLoad{Name: "m", Parallel: 2, FlashAttn: "on"}}}
	if got := c.nodes["a"].Profiles; !reflect.DeepEqual(got, want) {
		t.Errorf("saved %+v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(c.dataDir, "nodes.json")); !strings.Contains(string(b), "Tuned: m") {
		t.Error("the profile is gone after a restart")
	}
	wantReply(t, "stop after the end", askNodeRoute(c.handleCancelTune, "POST", "a", ""), 409, "No tuning run")
}

func TestTuneOutcomes(t *testing.T) {
	long := strings.Repeat("long-model-name-", 5)
	full := make([]LoadProfile, maxLoadProfiles)
	for i := range full {
		full[i].Name = fmt.Sprint("mine ", i)
	}
	for _, tc := range []struct {
		name, model string
		profiles    []LoadProfile
		answer      AskAnswer
		state       string
		saved, note string
		err         string
	}{
		{"nothing better", "m", nil, tuned(TuneResult{Slots: 1}), "done", "", "nothing was saved", ""},
		{"only more calls at once", "m", nil, tuned(TuneResult{Slots: 4}), "done", "Tuned: m", "", ""},
		{"better for one call", "m", nil, tuned(TuneResult{Improved: true, Slots: 1}), "done", "Tuned: m", "", ""},
		{"no room for a profile", "m", full, tuned(TuneResult{Improved: true, Slots: 1}), "done", "", "already has 20", ""},
		{"a long name", long, nil, tuned(TuneResult{Improved: true, Slots: 1}), "done", ("Tuned: " + long)[:60], "", ""},
		{"failed", "m", nil, AskAnswer{Error: "the first timing run failed: out of memory"}, "failed", "", "", "out of memory"},
	} {
		c, g, answers := tuneFixture(t)
		g.hello(func(h *Hello) { h.Models = []ModelInfo{{Name: tc.model}} })
		c.nodes["a"].Profiles = tc.profiles
		wantReply(t, tc.name, askNodeRoute(c.handleStartTune, "POST", "a", `{"model":"`+tc.model+`","ctx":4096}`), 202, "ok")
		answers <- tc.answer
		run := tuneEnds(t, c)
		if run.State != tc.state || run.Saved != tc.saved || !strings.Contains(run.Note, tc.note) || (tc.note == "") != (run.Note == "") || !strings.Contains(run.Error, tc.err) {
			t.Errorf("%s: %+v", tc.name, run)
		}
		want := len(tc.profiles)
		if tc.saved != "" {
			want++
		}
		if got := len(c.nodes["a"].Profiles); got != want {
			t.Errorf("%s: %d profiles, want %d", tc.name, got, want)
		}
	}

	c, _, _ := tuneFixture(t)
	for body, want := range map[string]string{`{`: "name the model", `{}`: "name the model", `{"model":"m","ctx":-1}`: "out of range", `{"model":"m","ctx":4194305}`: "out of range"} {
		wantReply(t, body, askNodeRoute(c.handleStartTune, "POST", "a", body), 400, want)
	}
	wantReply(t, "not on the node", askNodeRoute(c.handleStartTune, "POST", "a", `{"model":"x"}`), 409, "not stored on this node")
	wantReply(t, "stop with no run", askNodeRoute(c.handleCancelTune, "POST", "a", ""), 409, "No tuning run")
}

// vllmFixture: node "a" has a 24 GB card and vLLM; "folder" is a model only vLLM can serve.
func vllmFixture(t *testing.T) (*Controller, *loadNode) {
	t.Helper()
	c, g := loadFixture(t)
	g.hello(func(h *Hello) {
		h.GPUs = []GPUInfo{{Vendor: "nvidia", Name: "RTX 4090", VRAMBytes: 24 << 30}}
		h.Engines = []EngineInfo{{Name: engineVLLM, Version: vllmVersion, Eligible: true}}
		h.Tools = []ToolInfo{{Name: "uv"}}
	})
	c.models["folder"] = &ModelRec{Name: "folder", Label: "Folder", Status: "ready", Format: modelFormatHF, Storage: "direct", Repo: "org/folder",
		HFFiles: []string{"config.json", "model.safetensors"}, BytesTotal: 8 << 30, Ctx: 32768,
		Files: []ModelFile{{Path: "config.json", Bytes: 900}, {Path: "model.safetensors", Bytes: 8 << 30}}}
	return c, g
}

func TestLoadAFolderModel(t *testing.T) {
	c, g := vllmFixture(t)
	if err := runLoad(t, c, ModelLoad{Name: "folder", Ctx: 8192, Parallel: 4, ExtraArgs: []string{"--trust-remote-code"}, FlashAttn: "on"}); err != nil {
		t.Fatal(err)
	}
	// No llama.cpp build is installed for it, and only what vLLM takes is passed on.
	wantTold(t, "a folder model", g, "model.fetch folder", "model.load folder")
	var ml ModelLoad
	g.body(t, "model.load", &ml)
	if want := (ModelLoad{Name: "folder", Engine: engineVLLM, Ctx: 8192, Parallel: 4}); !reflect.DeepEqual(ml, want) {
		t.Errorf("sent %+v, want %+v", ml, want)
	}

	c, g = vllmFixture(t)
	g.fails("model.fetch", "model.fetch", "folder", "disk full")
	if err := runLoad(t, c, ModelLoad{Name: "folder"}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("copy failed: %v", err)
	}
	wantTold(t, "after a failed copy", g, "model.fetch folder")

	c, g = vllmFixture(t)
	g.fails("model.load", "model.load", "folder", "CUDA out of memory")
	if err := runLoad(t, c, ModelLoad{Name: "folder"}); err == nil || !strings.Contains(err.Error(), "CUDA out of memory") {
		t.Errorf("start failed: %v", err)
	}

	c, g = vllmFixture(t)
	c.nodes["a"].Pool = []string{"b"}
	if err := c.loadVLLMPipeline(context.Background(), "a", c.models["folder"], ModelLoad{Name: "folder"}); err == nil || !strings.Contains(err.Error(), "pooling") {
		t.Errorf("on a pool: %v", err)
	}
	if l := g.told(); len(l) != 0 {
		t.Errorf("a pool was sent %v", l)
	}
}

func TestInstallAndRemoveVLLM(t *testing.T) {
	c, g := vllmFixture(t)
	install := func() *httptest.ResponseRecorder {
		return askNodeRoute(c.handleInstallEngine, "POST", "a", `{"engine":"vllm"}`)
	}
	engine := func(f func(*EngineInfo)) {
		g.hello(func(h *Hello) {
			e := EngineInfo{Name: engineVLLM, Eligible: true}
			f(&e)
			h.Engines = []EngineInfo{e}
		})
	}
	engine(func(e *EngineInfo) { e.Version = "99.0.0" })
	wantReply(t, "older than what is there", install(), 409, "already has the newer vLLM 99.0.0")
	engine(func(e *EngineInfo) { e.Installing = true })
	wantReply(t, "the node says it installs", install(), 409, "already being installed")
	wantReply(t, "not JSON", askNodeRoute(c.handleInstallEngine, "POST", "a", `{`), 400, "only engine")
	if l := g.told(); len(l) != 0 {
		t.Fatalf("refused, but the node was sent %v", l)
	}

	engine(func(e *EngineInfo) { e.Version = "0.1.0" })
	wantReply(t, "an update", install(), 202, "ok")
	wantReply(t, "a second click", install(), 409, "already being installed")
	waitFor(t, func() bool { return len(g.told()) > 0 })
	var ei EngineInstall
	g.body(t, "engine.install", &ei)
	if ei.Engine != engineVLLM || ei.Version != vllmVersion || ei.Uv != nil {
		t.Errorf("sent %+v", ei)
	}
	// Another job on the node that is not an install does not stand in the way.
	c.setNodeOp("a", OpStatus{Op: "engine", Target: engineVLLM, State: "done"})
	wantReply(t, "after it ended", install(), 202, "ok")

	// Removing it unloads a vLLM model for good; a llama.cpp model that runs keeps its place.
	for _, managed := range []bool{false, true} {
		c.mu.Lock()
		c.nodes["a"].LoadPrefs = &ModelLoad{Name: "x"}
		c.liveLocked("a").hb = &Heartbeat{LoadedModel: "x", EngineManaged: managed}
		c.mu.Unlock()
		wantReply(t, "remove", askNodeRoute(c.handleRemoveEngine, "DELETE", "a", ""), 202, "ok")
		c.mu.Lock()
		if kept := c.nodes["a"].LoadPrefs != nil; kept == managed {
			t.Errorf("vLLM serves the model: %v, but comes back at the next start: %v", managed, kept)
		}
		c.mu.Unlock()
	}
	waitFor(t, func() bool { return strings.Count(strings.Join(g.told(), "\n"), "engine.remove") == 2 })
	c.mu.Lock()
	c.pipelines["a"] = &pipeline{}
	c.mu.Unlock()
	wantReply(t, "remove while a model is set up", askNodeRoute(c.handleRemoveEngine, "DELETE", "a", ""), 409, "setting up a model")
	wantReply(t, "remove from no node", askNodeRoute(c.handleRemoveEngine, "DELETE", "nope", ""), 404, "no such node")
	c.mu.Lock()
	c.liveLocked("a").conn = nil
	c.mu.Unlock()
	wantReply(t, "remove from an offline node", askNodeRoute(c.handleRemoveEngine, "DELETE", "a", ""), 409, "offline")
	if err := c.installEngineOn(context.Background(), "a", vllmVersion); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Errorf("install on an offline node: %v", err)
	}
}

// A look-up that fails is shown, does not forget the version found before, and is not repeated all the time.
func TestVLLMVersionLookup(t *testing.T) {
	asked, status, body := 0, 200, `{"releases":{"99.1.0":[{"yanked":false}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_PYPI_URL", srv.URL)
	c := poolTestController(t)
	wantReply(t, "check now", askNodeRoute(c.handleCheckEngine, "POST", "", ""), 200, `"latest":"99.1.0"`)
	c.refreshVLLM(false)
	if asked != 1 {
		t.Errorf("asked %d times within 12 hours", asked)
	}
	for _, tc := range []struct {
		status     int
		body, want string
	}{{503, "", "PyPI"}, {200, `{"releases":{}}`, "no vLLM release"}} {
		status, body = tc.status, tc.body
		wantReply(t, "a failed check", askNodeRoute(c.handleCheckEngine, "POST", "", ""), 502, tc.want)
		if _, latest := c.vllmVersions(); latest != "99.1.0" {
			t.Errorf("the version found before is lost: %q", latest)
		}
	}
	srv.Close()
	wantReply(t, "PyPI cannot be reached", askNodeRoute(c.handleCheckEngine, "POST", "", ""), 502, "could not look for a newer vLLM")
}

func TestFolderModelConfig(t *testing.T) {
	for _, tc := range []struct {
		status       int
		body         string
		start, limit int
		err          string
	}{
		{200, `{"max_position_embeddings":4096}`, 4096, 4096, ""},
		{200, `{"max_position_embeddings":262144}`, vllmDefaultCtx, 262144, ""},
		{200, `{}`, vllmDefaultCtx, 0, ""},
		{200, `<html>`, 0, 0, "could not be read"},
		{401, ``, 0, 0, "accept its license"},
		{403, ``, 0, 0, "accept its license"},
		{500, ``, 0, 0, "config.json"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		start, limit, err := poolTestController(t).hfFolderConfig(context.Background(), srv.URL, "org/m")
		srv.Close()
		if start != tc.start || limit != tc.limit || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%d %s: %d %d %v", tc.status, tc.body, start, limit, err)
		}
	}
}

// Folder models are offered only where vLLM can serve them, with the reason when they do not fit.
func TestFolderModelsOffered(t *testing.T) {
	c, g := vllmFixture(t)
	c.models["huge"] = &ModelRec{Name: "huge", Label: "A huge one", Status: "ready", Format: modelFormatHF, Files: []ModelFile{{Path: "model.safetensors", Bytes: 60 << 30}}}
	c.models["loading"] = &ModelRec{Name: "loading", Status: "downloading", Format: modelFormatHF}
	g.hello(func(h *Hello) { h.Models = []ModelInfo{{Name: "folder"}} })
	c.liveLocked("b").conn = nil
	c.nodes["b"].Hello.Engines, c.nodes["b"].Hello.GPUs = c.nodes["a"].Hello.Engines, []GPUInfo{{Vendor: "nvidia", VRAMBytes: 8 << 30}}
	opts := c.vllmOptionsLocked("a")
	if len(opts) != 2 || opts[0].Name != "huge" || opts[1].Name != "folder" {
		t.Fatalf("offered %+v", opts)
	}
	if o := opts[0]; o.Fit != fitNo || !strings.Contains(o.Reason, "GPU memory") || o.OnNode {
		t.Errorf("too big: %+v", o)
	}
	if o := opts[1]; o.Fit != fitVRAM || o.Reason != "" || !o.OnNode || o.Engine != engineVLLM {
		t.Errorf("fits: %+v", o)
	}
	if o := c.vllmOptionsLocked("d"); len(o) != 0 {
		t.Errorf("offered on a node without vLLM: %+v", o)
	}
	fits := c.vllmFitsLocked(c.models["folder"].Files)
	if len(fits) != 2 || fits[0].NodeID != "a" || fits[0].Fit != fitVRAM || !fits[0].Online || fits[1].NodeID != "b" || fits[1].Fit != fitNo || fits[1].Online {
		t.Errorf("fits: %+v", fits)
	}
}

// trialFixture: node "a" runs llama.cpp b300 on trial, with a model loaded; the others stay on b200.
func trialFixture(t *testing.T, answer *JobResult) *Controller {
	t.Helper()
	return trialFixtureCalls(t, func(c *Controller, _ int) *JobResult { // c.mu is held
		if answer.Status == "unloaded" {
			c.liveLocked("a").hb = &Heartbeat{}
		}
		return answer
	})
}

// trialFixtureCalls is trialFixture with an answer for each check call (1, 2, ...). It may change what the node reports.
func trialFixtureCalls(t *testing.T, answer func(c *Controller, call int) *JobResult) *Controller {
	t.Helper()
	calls := 0
	c, g := loadFixture(t)
	c.jobs = map[string]*JobRec{}
	g.hello(func(h *Hello) { h.Runtime = &RuntimeInfo{Build: "b300", Variant: h.Runtime.Variant} })
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true}
	c.rtCache.stLoaded = true
	c.rtCache.st = settledState{Build: "b200", Since: time.Now(), Trial: "b300", TrialNode: "a", TrialStart: time.Now()}
	g.answer["job.dispatch"] = func(b json.RawMessage) {
		var job JobDispatch
		json.Unmarshal(b, &job)
		c.mu.Lock()
		defer c.mu.Unlock()
		calls++
		res := answer(c, calls)
		if j := c.jobs[job.JobID]; j != nil && j.wait != nil {
			j.wait <- res
		}
	}
	return c
}

// A trial build moves on to the other nodes only after a model really answered on it, and is dropped for good
// only when the build itself was at fault.
func TestTrialIsProvenByAnAnswer(t *testing.T) {
	ok := &JobResult{Status: "succeeded", Output: json.RawMessage(`{"text":"OK"}`)}
	c := trialFixture(t, ok)
	c.proveTrial("b") // not the node on trial
	if !c.rtCache.st.Proven.IsZero() {
		t.Fatal("another node's load proved the trial")
	}
	c.proveTrial("a")
	if st := c.rtCache.st; st.Proven.IsZero() || st.Trial != "b300" || st.Build != "b200" {
		t.Errorf("after an answer: %+v", st)
	}
	v := c.settledStatus()
	if !v.Proven || v.Trial != "b300" || v.TrialNode != "node-a" || !v.FollowsAt.Equal(c.rtCache.st.Proven.Add(settledSoak)) || !v.MovesAt.IsZero() {
		t.Errorf("shown: %+v", v)
	}
	// It is remembered over a restart.
	c.rtCache.st, c.rtCache.stLoaded = settledState{}, false
	if st := c.settledLockedLoad(); st.Proven.IsZero() || st.TrialNode != "a" {
		t.Errorf("after a restart: %+v", st)
	}
	if err := c.settledAction("promote"); err != nil || c.rtCache.st.Build != "b300" || c.rtCache.st.Trial != "" {
		t.Errorf("promote: %v %+v", err, c.rtCache.st)
	}

	bad := &JobResult{Status: "failed", Error: errf("inference_failed", false, "garbage output")}
	c = trialFixture(t, bad)
	c.proveTrial("a")
	if st := c.rtCache.st; st.Trial != "" || !strings.Contains(st.Failed["b300"], "garbage output") || st.Build != "b200" {
		t.Errorf("after a failed answer: %+v", st)
	}
	if v := c.settledStatus(); !reflect.DeepEqual(v.Failed, []string{"b300"}) || !v.MovesAt.Equal(v.Since.Add(settledMinAge)) {
		t.Errorf("shown: %+v", v)
	}

	for name, set := range map[string]func(c *Controller){
		"the node is on another build":     func(c *Controller) { c.nodes["a"].Hello.Runtime.Build = "b200" },
		"another model server answers":     func(c *Controller) { c.peekLiveLocked("a").hb.Engine = "vLLM" },
		"the model was unloaded meanwhile": func(c *Controller) { bad.Status = "unloaded" },
	} {
		c = trialFixture(t, bad)
		set(c)
		c.proveTrial("a")
		if st := c.rtCache.st; st.Trial != "b300" || !st.Proven.IsZero() || len(st.Failed) != 0 {
			t.Errorf("%s says nothing about the build, but: %+v", name, st)
		}
	}
}

func TestTrialButtons(t *testing.T) {
	c := trialFixture(t, nil)
	refused := func(action, want string) {
		t.Helper()
		if err := c.settledAction(action); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", action, err, want)
		}
	}
	refused("promote", "proven itself")
	refused("update", "already on trial")
	refused("other", "unknown action")
	if st := c.rtCache.st; st.Trial != "b300" || st.Build != "b200" || st.Force {
		t.Errorf("a refused button changed something: %+v", st)
	}

	// Only the node on trial can end it.
	c.settledFailNode("b", c.nodes["b"].Hello.Runtime.Variant, "b300", "did not start")
	if c.rtCache.st.Trial != "b300" {
		t.Error("another node ended the trial")
	}
	c.settledFailNode("a", c.nodes["a"].Hello.Runtime.Variant, "b300", "did not start")
	if st := c.rtCache.st; st.Trial != "" || st.Failed["b300"] != "did not start" {
		t.Errorf("%+v", st)
	}
	if err := c.settledAction("update"); err != nil || !c.rtCache.st.Force {
		t.Errorf("update: %v %+v", err, c.rtCache.st)
	}
	c.settings.LlamaBuild = "b200"
	refused("update", "pinned")
}

// The controller keeps the archives nodes may still need, by the record beside each, and gives each node the one
// it was told to install.
func TestKeptArchives(t *testing.T) {
	c := poolTestController(t)
	c.rtCache = &runtimeCache{stLoaded: true}
	const v = "linux-x64-cpu"
	dir := filepath.Join(c.runtimeDir(), v)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "l.tar.gz"), []byte("x"), 0o644)
	rec := RuntimeRec{Variant: v, Build: "b5", Archive: "l.tar.gz", Repo: "org/fork"}
	put := func(r RuntimeRec) {
		b, _ := json.Marshal(r)
		os.WriteFile(filepath.Join(dir, "rec-b5.json"), b, 0o644)
	}
	put(rec)
	if c.keptRec(v, "b5", "org/fork") == nil {
		t.Fatal("a stored build is not found")
	}
	if c.keptRec(v, "b5", llamaDefaultRepo) != nil {
		t.Error("a build of another repository was taken for llama.cpp's own")
	}
	for name, change := range map[string]func(r *RuntimeRec){
		"the archive is gone":        func(r *RuntimeRec) { r.Archive = "gone.tar.gz" },
		"a path outside the folder":  func(r *RuntimeRec) { r.Archive = "../" + v + "/l.tar.gz" },
		"no archive named":           func(r *RuntimeRec) { r.Archive = "" },
		"a record of another build":  func(r *RuntimeRec) { r.Build = "b6" },
		"a record of other hardware": func(r *RuntimeRec) { r.Variant = "linux-x64-cuda" },
	} {
		r := rec
		change(&r)
		put(r)
		if got := c.keptRec(v, "b5", "org/fork"); got != nil {
			t.Errorf("%s, but it is used: %+v", name, got)
		}
	}
	rec.Repo = ""
	put(rec)
	if c.keptRec(v, "b5", llamaDefaultRepo) == nil {
		t.Error("a record from before repositories were noted is llama.cpp's own")
	}

	c.setServe("a", &rec)
	c.setServe("b", &RuntimeRec{Variant: v, Archive: "other.tar.gz"})
	if a, b, d := c.serveFor("a", v), c.serveFor("b", v), c.serveFor("d", v); a != "l.tar.gz" || b != "other.tar.gz" || d != "" {
		t.Errorf("served %q %q %q", a, b, d)
	}
}
