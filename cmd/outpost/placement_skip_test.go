package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	model7b = "qwen2.5-coder-7b-q4km"
	model3b = "qwen2.5-coder-3b-q4km"
)

// lineupCtl has the given empty, idle nodes, each with the 7b model on its disk, and the coding role pinned to it.
func lineupCtl(t *testing.T, nodes ...string) *Controller {
	t.Helper()
	hellos, hbs, conns := map[string]*Hello{}, map[string]*Heartbeat{}, map[string]*nodeConn{}
	for _, id := range nodes {
		h := bigCPU()
		h.Models = []ModelInfo{{Name: model7b, Bytes: catalogEntry(model7b).Bytes}}
		hellos[id], hbs[id], conns[id] = h, &Heartbeat{}, &nodeConn{}
	}
	c := loadOptsCtl(hellos)
	setHB(c, hbs)
	setConns(c, conns)
	c.catShapes, c.dataDir, c.pipelines = fakeCatalogShapes(), t.TempDir(), map[string]*pipeline{}
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: model7b}, {Role: roleGeneral, Keep: "demand"}}
	libModel(c, model7b, false)
	libModel(c, model3b, false)
	return c
}

func (c *Controller) isTurnedDown(id, model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.turnedDownLocked(id, model, time.Now())
}

func undoPlace(c *Controller, id string) (int, string) {
	rec := httptest.NewRecorder()
	c.handlePlacementUndo(rec, httptest.NewRequest("POST", "/api/placement/undo", strings.NewReader(`{"id":"`+id+`"}`)))
	return rec.Code, rec.Body.String()
}

func TestLineupLeavesAFailedModelAlone(t *testing.T) {
	c := lineupCtl(t, "n")
	tries := 0
	c.pipelineStub = func(ctx context.Context, id string, ml ModelLoad) error {
		tries++
		c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "loading"}) // as loadPipelineOn
		return errors.New("out of memory")
	}
	pass := func(want int, when string) {
		t.Helper()
		for range 4 {
			c.fillLineup(context.Background())
		}
		if tries != want {
			t.Fatalf("%s: %d loads, want %d", when, tries, want)
		}
	}
	pass(1, "at first")
	failed := func() (n int) {
		c.nt.mu.Lock()
		defer c.nt.mu.Unlock()
		for _, x := range c.nt.recent {
			if x.Event == "model_failed" {
				n++
			}
		}
		return n
	}
	waitFor(t, func() bool { return failed() > 0 })
	if n := failed(); n != 1 {
		t.Errorf("%d notifications, want 1", n)
	}

	live := func(f func(h *Hello)) { // a report of the same run of the node's program
		c.mu.Lock()
		defer c.mu.Unlock()
		h := *c.nodes["n"].Hello
		f(&h)
		c.nodes["n"].Hello = &h
		c.turnedDownHelloLocked("n", &h, true)
	}
	files := c.nodes["n"].Hello.Models
	live(func(*Hello) {})
	pass(1, "the node reported again")
	live(func(h *Hello) { h.Models = nil })
	if !c.isTurnedDown("n", model7b) {
		t.Error("a file that is gone counts as a reason to try again")
	}
	live(func(h *Hello) { h.Models = files })
	pass(2, "the same file was fetched again")
	live(func(h *Hello) { h.Runtime = &RuntimeInfo{Build: "b99999"} })
	pass(3, "another llama.cpp build")
	c.mu.Lock()
	c.models[model7b].gen++
	c.mu.Unlock()
	pass(4, "downloaded to the library again")
	c.mu.Lock()
	d := c.lives["n"].turnedDown[model7b]
	c.mu.Unlock()
	if d.wait != 8*benchRetry {
		t.Errorf("the wait after four failures is %s", d.wait)
	}
	c.mu.Lock()
	d.at = time.Now().Add(-d.wait - time.Second)
	c.lives["n"].turnedDown[model7b] = d
	c.mu.Unlock()
	pass(5, "the wait is over")
	c.mu.Lock()
	c.turnedDownHelloLocked("n", c.nodes["n"].Hello, false)
	c.mu.Unlock()
	pass(6, "the node restarted")
	rec := httptest.NewRecorder()
	c.handleSavePlacement(rec, httptest.NewRequest("POST", "/api/placement", strings.NewReader(`{"roles":[{"role":"coding","model":"`+model7b+`"},{"role":"general","keep":"demand"}]}`)))
	pass(7, "the lineup was saved")
	c.setNodeOp("n", OpStatus{Op: "model.load", Target: model7b, State: "ready"})
	if c.isTurnedDown("n", model7b) {
		t.Error("still left alone after it loaded there")
	}
}

func TestLineupDoesNotCountALoadThatNeverRan(t *testing.T) {
	for _, err := range []error{errNodeSettingUp, errNodeStayedBusy, errNodeAway} {
		c := lineupCtl(t, "n")
		c.loadStub = func(context.Context, *chatLoadPlan) error { return err }
		c.fillLineup(context.Background())
		if c.isTurnedDown("n", model7b) {
			t.Errorf("%v: the model is left alone", err)
		}
	}
}

// A model that failed on one node goes to the next one, and the role's fallback fills in when there is none.
func TestLineupGoesOnAfterAFailure(t *testing.T) {
	c := lineupCtl(t, "a", "b")
	var got []string
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error {
		got = append(got, p.Node+" "+p.Model)
		return errors.New("out of memory")
	}
	for range 4 {
		c.fillLineup(context.Background())
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"a " + model7b, "b " + model7b}) {
		t.Fatalf("loads: %v", got)
	}
	c.settings.Roles[0].Fallbacks = []string{model3b}
	c.settings.PlacementAutoGB = 1000
	var why string
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error { got, why = []string{p.Model}, p.Why; return nil }
	c.fillLineup(context.Background())
	if !slices.Equal(got, []string{model3b}) || !strings.Contains(why, "left alone for now") {
		t.Errorf("loads %v, why %q", got, why)
	}
}

func TestUndoneModelIsNotKeptReadyAgain(t *testing.T) {
	c := lineupCtl(t, "n")
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: model7b, InferenceRdy: true}
	sent := quietNode(t, c, "n")
	c.recordPlace(PlaceEvent{Node: "n", Action: "load", Model: model7b, Why: "kept ready (coding)"})
	if code, body := undoPlace(c, c.placeEvents()[0].ID); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := <-sent; got != "model.unload" {
		t.Fatalf("the node was sent %s", got)
	}
	ev := c.placeEvents()[0]
	if ev.Action != "unload" || ev.Model != model7b {
		t.Errorf("logged as %+v", ev)
	}
	c.mu.Lock()
	c.liveLocked("n").hb = &Heartbeat{}
	c.turnedDownHelloLocked("n", c.nodes["n"].Hello, false) // a node that restarts does not change what the person chose
	c.retryLoadsLocked()
	c.mu.Unlock()
	loads := 0
	c.loadStub = func(context.Context, *chatLoadPlan) error { loads++; return nil }
	if got := c.fillLineup(context.Background()); len(got) != 0 {
		t.Fatalf("started %v after the undo", got)
	}
	// Undoing that asks for it again.
	c.pipelineStub = func(context.Context, string, ModelLoad) error { return nil }
	if code, body := undoPlace(c, ev.ID); code != 200 {
		t.Fatalf("undo of the undo: %d %s", code, body)
	}
	if c.isTurnedDown("n", model7b) {
		t.Error("still turned down after the undo was undone")
	}
	c.mu.Lock()
	c.liveLocked("n").hb = &Heartbeat{recv: time.Now().Add(time.Second)} // its next report: the stand-in load started nothing
	c.mu.Unlock()
	c.fillLineup(context.Background())
	if loads != 1 {
		t.Errorf("%d loads after that, want 1", loads)
	}
}

func TestUndoOfAnUndoLoadsTheModelAgain(t *testing.T) {
	c := lineupCtl(t, "n")
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: model7b, InferenceRdy: true}
	var loads []string
	c.pipelineStub = func(_ context.Context, id string, ml ModelLoad) error {
		loads = append(loads, ml.Name)
		c.mu.Lock()
		c.liveLocked(id).hb = &Heartbeat{LoadedModel: ml.Name, InferenceRdy: true}
		c.mu.Unlock()
		return nil
	}
	c.recordPlace(PlaceEvent{Node: "n", Action: "load", Model: model7b, Prev: model3b, Why: "for a chat"})
	for range 2 {
		if code, body := undoPlace(c, c.placeEvents()[0].ID); code != 200 {
			t.Fatalf("%d %s", code, body)
		}
	}
	if !slices.Equal(loads, []string{model3b, model7b}) {
		t.Errorf("loads: %v", loads)
	}
}

// Undo of an old line leaves alone what somebody loaded there later.
func TestUndoIsRefusedWhenTheNodeHasAnotherModel(t *testing.T) {
	for name, set := range map[string]func(c *Controller){
		"pooled": func(c *Controller) {
			c.nodes["n"].LoadPrefs, c.nodes["n"].Pool = &ModelLoad{Name: "by-hand"}, []string{"h"}
			c.liveLocked("n").hb = &Heartbeat{LoadedModel: "by-hand"}
		},
		"another": func(c *Controller) {
			c.nodes["n"].LoadPrefs = &ModelLoad{Name: "by-hand"}
			c.liveLocked("n").hb = &Heartbeat{LoadedModel: "by-hand"}
		},
		"loaded a moment ago": func(c *Controller) {
			c.nodes["n"].LoadPrefs = &ModelLoad{Name: "by-hand"}
			c.recordNodeOpLocked("n", OpStatus{Op: "model.load", Target: "by-hand", State: "ready"})
		},
		"loading": func(c *Controller) { c.pipelines["n"] = &pipeline{} },
		"empty":   func(c *Controller) { c.liveLocked("n").hb = &Heartbeat{} },
		"offline": func(c *Controller) { c.liveLocked("n").conn = nil },
	} {
		t.Run(name, func(t *testing.T) {
			c := lineupCtl(t, "n", "h")
			c.liveLocked("n").hb = &Heartbeat{LoadedModel: model7b, InferenceRdy: true}
			sent := quietNode(t, c, "n")
			c.recordPlace(PlaceEvent{Node: "n", Action: "load", Model: model7b, Why: "kept ready (coding)"})
			c.mu.Lock()
			c.nodes["n"].LoadPrefs = &ModelLoad{Name: model7b}
			set(c)
			before := *c.nodes["n"].LoadPrefs
			c.mu.Unlock()
			if name == "empty" {
				c.nodes["n"].LoadPrefs = nil
			}
			if code, body := undoPlace(c, c.placeEvents()[0].ID); code != 409 {
				t.Errorf("%d %s", code, body)
			}
			if len(sent) != 0 {
				t.Errorf("the node was sent %s", <-sent)
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if name != "empty" && (c.nodes["n"].LoadPrefs == nil || c.nodes["n"].LoadPrefs.Name != before.Name) {
				t.Errorf("load settings are now %+v", c.nodes["n"].LoadPrefs)
			}
			if c.turnedDownLocked("n", model7b, time.Now()) {
				t.Error("a refused undo turned the model down")
			}
		})
	}
}

// One load can fill two roles, also before the node's next report; and a setting changed during it counts.
func TestLineupLooksAgainAfterEachLoad(t *testing.T) {
	for _, reported := range []bool{true, false} {
		c := lineupCtl(t, "a", "b")
		c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: model7b}}
		c.loadStub = func(_ context.Context, p *chatLoadPlan) error {
			c.mu.Lock()
			defer c.mu.Unlock()
			if reported {
				c.liveLocked(p.Node).hb = &Heartbeat{LoadedModel: p.Model, InferenceRdy: true}
			}
			return nil
		}
		if got := c.fillLineup(context.Background()); len(got) != 1 {
			t.Errorf("reported %v: started %v, want one load", reported, got)
		}
	}
	c := lineupCtl(t, "a", "b")
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: model7b, Fallbacks: []string{model3b}}, {Role: roleGeneral, Model: model3b}}
	for _, n := range c.nodes {
		n.Hello.Models = append(n.Hello.Models, ModelInfo{Name: model3b, Bytes: catalogEntry(model3b).Bytes})
	}
	c.loadStub = func(context.Context, *chatLoadPlan) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.settings.Placement = placeLoaded
		return errors.New("out of memory")
	}
	if got := c.fillLineup(context.Background()); len(got) != 1 {
		t.Errorf("started %v after Placement was set to Loaded only", got)
	}
}

func TestLineupPassesOverAnAttachedServer(t *testing.T) {
	c := lineupCtl(t, "a", "z")
	c.peekLiveLocked("a").hb.Engine = "Strata"
	for range 10 { // the nodes are looked at in no fixed order
		if p, _ := c.planEmptyNode(needCoding, "", false); p == nil || p.Node != "z" {
			t.Fatalf("plan %+v", p)
		}
	}
}

func TestBestAllSkipsANodeAnAutomaticLoadHasClaimed(t *testing.T) {
	c := lineupCtl(t, "n")
	c.nodes["n"].ChatSwitch = bp(true)
	c.mu.Lock()
	c.liveLocked("n").placing = &placing{model: "other", done: make(chan struct{})}
	rows := c.bestAllPlanLocked()
	c.mu.Unlock()
	if len(rows) != 1 || rows[0].State != "skip" {
		t.Errorf("preview: %+v", rows)
	}
	rec := httptest.NewRecorder()
	c.handleBestAllApply(rec, httptest.NewRequest("POST", "/api/placement/best-all", bytes.NewBufferString(`{"picks":[{"node":"n","model":"`+model7b+`"}]}`)))
	var res struct{ Started int }
	if json.Unmarshal(rec.Body.Bytes(), &res); res.Started != 0 {
		t.Errorf("apply: %s", rec.Body)
	}
}

// The Unload button on a node whose model an "Always ready" role keeps loaded: the model came back at the next look.
func TestUnloadedModelIsNotKeptReadyAgain(t *testing.T) {
	c := lineupCtl(t, "n")
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: model7b, InferenceRdy: true}
	sent := quietNode(t, c, "n")
	r := httptest.NewRequest("POST", "/x", nil)
	r.SetPathValue("id", "n")
	w := httptest.NewRecorder()
	c.handleUnloadModel(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	<-sent
	if !c.isTurnedDown("n", model7b) {
		t.Error("the lineup would load it again")
	}
}
