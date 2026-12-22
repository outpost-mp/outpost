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
		c.lastHB[p.Node] = &Heartbeat{LoadedModel: p.Model, InferenceRdy: true}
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
	for _, p := range []string{"/anthropic/v1/models", "/ollama/api/tags"} {
		if s := get(p); !strings.Contains(s, byNameModel) || !strings.Contains(s, `"auto"`) || strings.Contains(s, "nomic") {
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
		"busy":          {func(c *Controller) { c.reserved["n"] = 1 }, 503, "busy"},
		"paused":        {func(c *Controller) { c.lastHB["n"].Paused = true }, 503, "paused"},
		"claimed":       {func(c *Controller) { c.apiLoads = map[string]*apiLoad{"other": {node: "n"}} }, 503, "busy"},
		"just switched": {func(c *Controller) { c.chatSw.noteSwitch("n") }, 503, "minutes ago"},
		"manual":        {func(c *Controller) { c.nodes["n"].setModelControl("manual") }, 404, "change its model"},
		"ask first":     {func(c *Controller) { c.settings.Placement = placeAsk }, 404, "Placement"},
		"too big":       {func(c *Controller) { c.nodes["n"].Hello.RAMBytes = 1 * tgb }, 404, "fit"},
		"downloading":   {func(c *Controller) { c.models[byNameModel].Status = "downloading" }, 503, "still being added"},
		"over the limit": {func(c *Controller) {
			c.settings.PlacementAutoGB = 1
			c.nodes["n"].Hello.Models = nil
		}, 404, "limit"},
		"load failed": {func(c *Controller) {
			c.loadStub = func(context.Context, *chatLoadPlan) error { return errors.New("out of memory") }
		}, 502, "out of memory"},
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
	c.conns["n2"] = c.conns["n"]
	c.lastHB["n2"] = &Heartbeat{LoadedModel: "", InferenceRdy: false}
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
	second := make(chan error, 1)
	go func() { second <- c.ensureModelReady(context.Background(), byNameModel, false) }()
	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the client that left got %v", err)
	}
	time.Sleep(50 * time.Millisecond) // the second request must be waiting, not loading a copy of its own
	close(release)
	if err := <-second; err != nil || loads.Load() != 1 || len(started) != 0 {
		t.Fatalf("second request: %v, %d loads, %d more started", err, loads.Load(), len(started))
	}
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
	c.lastHB["n"] = &Heartbeat{LoadedModel: byNameModel} // named by the heartbeat before it is ready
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
	c.lastHB["dead"] = &Heartbeat{LoadedModel: byNameModel, InferenceRdy: true}
	c.mu.Unlock()
	if err := c.ensureModelReady(context.Background(), byNameModel, true); err != nil || loads.Load() != 1 {
		t.Fatalf("%v, %d loads", err, loads.Load())
	}
}
