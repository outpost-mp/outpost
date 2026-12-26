package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPlacementModeDefaults(t *testing.T) {
	if placementMode(Settings{}) != placeAuto {
		t.Error("the default must be automatic")
	}
	if placementMode(Settings{Placement: "ask"}) != placeAsk || placementMode(Settings{Placement: "loaded"}) != placeLoaded {
		t.Error("saved modes are kept")
	}
	if placementMode(Settings{Placement: "nonsense"}) != placeAuto {
		t.Error("an unknown mode counts as automatic")
	}
	if placementAutoBytes(Settings{}) != 20<<30 || placementAutoBytes(Settings{PlacementAutoGB: 5}) != 5<<30 {
		t.Error("auto download limit")
	}
}

func TestRoleLineupDefaults(t *testing.T) {
	l := roleLineup(nil)
	if len(l) != 5 || l[0].Role != roleCoding || l[4].Role != rolePictures {
		t.Fatalf("lineup: %+v", l)
	}
	if l[0].Keep != "always" || l[2].Keep != "demand" {
		t.Errorf("default keep: %+v", l)
	}
	l = roleLineup([]RoleCfg{{Role: roleVision, Model: "m", Keep: "always"}, {Role: roleCoding, Keep: "bogus"}})
	if l[2].Model != "m" || l[2].Keep != "always" || l[0].Keep != "always" {
		t.Errorf("saved values: %+v", l)
	}
}

func TestModelControlSwitch(t *testing.T) {
	n := &NodeRec{}
	if n.modelControl() != "auto" || !n.chatSwitchOn() || !n.taskModelsOn() {
		t.Fatal("a new node is automatic")
	}
	n.setModelControl("manual")
	if n.modelControl() != "manual" || n.chatSwitchOn() || n.taskModelsOn() {
		t.Error("manual turns both switches off")
	}
	n.setModelControl("auto")
	if n.modelControl() != "auto" || !n.chatSwitchOn() || !n.taskModelsOn() {
		t.Error("auto turns both back on")
	}
	// Only one switch off is still automatic (the old per-feature settings keep working).
	n.ChatSwitch = bp(false)
	if n.modelControl() != "auto" {
		t.Error("one switch off is not manual")
	}
}

func TestPlacementLogKeepsNewestFirstAndPersists(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"n": {ID: "n", Name: "gpu-1"}}}
	c.recordPlace(PlaceEvent{Node: "n", Action: "load", Model: "a", Why: "one"})
	c.recordPlace(PlaceEvent{Node: "n", Action: "remove", Model: "b", Why: "two"})
	ev := c.placeEvents()
	if len(ev) != 2 || ev[0].Why != "two" || ev[0].NodeName != "gpu-1" || ev[0].ID == "" {
		t.Fatalf("events: %+v", ev)
	}
	// A new controller on the same folder reads the saved log.
	c2 := &Controller{dataDir: c.dataDir}
	if got := c2.placeEvents(); len(got) != 2 || got[1].Why != "one" {
		t.Errorf("not persisted: %+v", got)
	}
	for i := 0; i < placeLogMax+10; i++ {
		c.recordPlace(PlaceEvent{Node: "n", Action: "load", Model: "x"})
	}
	if len(c.placeEvents()) != placeLogMax {
		t.Errorf("log not capped: %d", len(c.placeEvents()))
	}
}

func TestRoleStatusAndManualNodes(t *testing.T) {
	c := switchCtl(bigCPU(), "qwen2.5-coder-7b-q4km")
	libModel(c, "qwen2.5-coder-7b-q4km", false)
	c.nodes["n"].Name = "gpu-1"
	c.mu.Lock()
	st := c.roleStatusLocked()
	c.mu.Unlock()
	if len(st) != 5 || st[0].State != "ready" || len(st[0].Nodes) != 1 || st[0].Nodes[0].Name != "gpu-1" {
		t.Fatalf("coding should be served: %+v", st[0])
	}
	if st[1].State != "ready" { // a coding model also serves general chat
		t.Errorf("general: %+v", st[1])
	}
	if st[2].State != "demand" {
		t.Errorf("vision: %+v", st[2])
	}
	c.nodes["n"].setModelControl("manual")
	c.mu.Lock()
	manual := c.manualNodesLocked()
	c.mu.Unlock()
	if len(manual) != 1 || manual[0] != "gpu-1" {
		t.Errorf("manual nodes: %v", manual)
	}
}

// In automatic mode a download under the limit starts at once, with no prompt.
func TestChatSwitchAutoLoadsWithoutAsking(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.settings.Placement, c.settings.PlacementAutoGB = "", 1000
	c.dataDir = t.TempDir()
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	var got *chatLoadPlan
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { got = p; return nil }
	old, oldDL := chatAskOther, chatAskDownload
	chatAskOther = time.Minute // a prompt would hang the test
	chatAskDownload = time.Minute
	defer func() { chatAskOther, chatAskDownload = old, oldDL }()
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "fix the bug in main.go"}}
	done := make(chan struct{})
	var note string
	go func() { _, note, _ = c.chatSwitch(context.Background(), "c1", "auto", hist); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second): // well under the one-minute prompt; a busy Windows runner needed more than 3 s
		t.Fatal("chatSwitch waited for an answer in automatic mode")
	}
	if got == nil || !got.Download || !strings.Contains(note, "Loaded") {
		t.Fatalf("plan %+v note %q", got, note)
	}
	ev := c.placeEvents()
	if len(ev) != 1 || ev[0].Action != "download" || !strings.Contains(ev[0].Why, "coding") {
		t.Errorf("log: %+v", ev)
	}
}

// Placement "Loaded only" never switches, and automatic mode with every node on Manual answers with what is loaded.
func TestChatSwitchLoadedOnlyAndManual(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { t.Error("loaded a model"); return nil }
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "fix the bug in main.go"}}
	c.settings.Placement = placeLoaded
	if need, note, abort := c.chatSwitch(context.Background(), "c1", "auto", hist); need != needCoding || note != "" || abort != nil {
		t.Errorf("loaded only: %s %q %v", need, note, abort)
	}
	c.settings.Placement = ""
	c.nodes["n"].setModelControl("manual")
	if _, note, _ := c.chatSwitch(context.Background(), "c1", "auto", hist); !strings.Contains(note, "Manual model control") {
		t.Errorf("manual nodes: %q", note)
	}
}

func TestEnsureModelReadyLoadsLibraryModel(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.settings.Placement = ""
	c.dataDir = t.TempDir()
	libModel(c, "qwen2.5-coder-3b-q4km", false)
	c.nodes["n"].Hello.Models = []ModelInfo{{Name: "qwen2.5-coder-3b-q4km", Bytes: catalogEntry("qwen2.5-coder-3b-q4km").Bytes}}
	var got string
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { got = p.Node + ":" + p.Model; return nil }
	if err := c.ensureModelReady(context.Background(), "qwen2.5-coder-3b-q4km", true); err != nil || got != "n:qwen2.5-coder-3b-q4km" {
		t.Fatalf("err %v got %q", err, got)
	}
	if ev := c.placeEvents(); len(ev) != 1 || !strings.Contains(ev[0].Why, "API") {
		t.Errorf("log: %+v", ev)
	}
	// A model that is already loaded is left alone; "ask" mode never loads.
	got = ""
	c.peekLiveLocked("n").hb.LoadedModel = "qwen2.5-coder-3b-q4km"
	_ = c.ensureModelReady(context.Background(), "qwen2.5-coder-3b-q4km", true)
	c.peekLiveLocked("n").hb.LoadedModel = ""
	c.settings.Placement = placeAsk
	_ = c.ensureModelReady(context.Background(), "qwen2.5-coder-3b-q4km", true)
	if got != "" {
		t.Errorf("loaded when it should not have: %q", got)
	}
}

// Always-ready roles only ever go on an empty node.
func TestFillLineupOnlyUsesEmptyNodes(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.settings.Placement, c.settings.PlacementAutoGB = "", 1000
	c.dataDir = t.TempDir()
	var loads []string
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { loads = append(loads, p.Model); return nil }
	started := c.fillLineup(context.Background())
	if len(started) == 0 || len(loads) == 0 {
		t.Fatalf("an empty idle node was not used: %v", started)
	}
	// A node whose GPU a game has taken is not empty for long: a load would take the GPU back.
	busy := switchCtl(bigCPU(), "")
	busy.settings.Placement, busy.settings.PlacementAutoGB, busy.dataDir = "", 1000, t.TempDir()
	for id := range busy.nodes {
		busy.peekLiveLocked(id).hb.GPUYielding = true
	}
	busy.loadStub = func(ctx context.Context, p *chatLoadPlan) error { t.Error("loaded during a game"); return nil }
	if s := busy.fillLineup(context.Background()); len(s) != 0 {
		t.Errorf("started %v during a game", s)
	}
	// With something loaded on the only node, nothing is replaced.
	c2 := switchCtl(bigCPU(), "some-other-model")
	c2.settings.Placement = ""
	c2.loadStub = func(ctx context.Context, p *chatLoadPlan) error { t.Error("replaced a loaded model"); return nil }
	if s := c2.fillLineup(context.Background()); len(s) != 0 {
		t.Errorf("started %v", s)
	}
}

func TestPlacementHTTP(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.settings.Placement = ""
	c.dataDir = t.TempDir()
	post := func(body string) int {
		rec := httptest.NewRecorder()
		c.handleSavePlacement(rec, httptest.NewRequest("POST", "/api/placement", strings.NewReader(body)))
		return rec.Code
	}
	if post(`{"mode":"banana"}`) != 400 || post(`{"auto_gb":0}`) != 400 || post(`{"roles":[{"role":"cats"}]}`) != 400 {
		t.Error("bad input accepted")
	}
	if post(`{"mode":"ask","auto_gb":8,"roles":[{"role":"vision","keep":"always"}]}`) != 200 {
		t.Fatal("good input refused")
	}
	if c.settings.Placement != placeAsk || c.settings.PlacementAutoGB != 8 || roleLineup(c.settings.Roles)[2].Keep != "always" {
		t.Errorf("not saved: %+v", c.settings)
	}
	if post(`{"mode":"auto"}`) != 200 || c.settings.Placement != "" {
		t.Errorf("auto is stored as empty: %q", c.settings.Placement)
	}
	rec := httptest.NewRecorder()
	c.handleGetPlacement(rec, httptest.NewRequest("GET", "/api/placement", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"roles"`) || !strings.Contains(rec.Body.String(), `"auto_gb":8`) {
		t.Errorf("get: %d %s", rec.Code, rec.Body.String())
	}
}

// A person's own model, or any chat model, chosen for Coding is loaded for it; the best fit still does not guess.
func TestOwnModelChosenForCodingIsPlanned(t *testing.T) {
	general := ""
	for _, e := range catalogNow() {
		if !e.Coding && !isAuxName(e.ID) && e.Bytes < 6*gb {
			general = e.ID
		}
	}
	for _, name := range []string{"my-own", general} {
		c := switchCtl(bigCPU(), "")
		c.models[name] = &ModelRec{Name: name, Status: "ready", Storage: "controller", BytesTotal: 5 * gb}
		c.nodes["n"].Hello.Models = []ModelInfo{{Name: name, Bytes: 5 * gb}}
		if p, why := c.planChatLoadFor(needCoding, name, false, false); p == nil || p.Model != name {
			t.Errorf("%s is not planned: %s", name, why)
		}
		if p, _ := c.planEmptyNode(needCoding, name, false); p == nil {
			t.Errorf("%s is not kept ready", name)
		}
		if p, _ := c.planChatLoadFor(needCoding, "", false, false); p != nil && p.Model == name {
			t.Errorf("the best fit for coding took %s", name)
		}
		c.mu.Lock()
		own, _ := c.roleServesLocked(RoleCfg{Role: roleCoding, Model: name}, needCoding, name)
		c.mu.Unlock()
		if !own {
			t.Errorf("%s, once loaded, does not count as serving its role", name)
		}
	}
}

func TestSavePlacementRefusesModelsARoleCannotUse(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir()
	c.models["plain"] = &ModelRec{Name: "plain", Status: "ready"}
	save := func(body string) (int, string) {
		w := httptest.NewRecorder()
		c.handleSavePlacement(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	for body, want := range map[string]int{
		`{"roles":[{"role":"coding","model":"nomic-embed-text"}]}`:  400,
		`{"roles":[{"role":"general","model":"qwen3-asr-0.6b"}]}`:   400,
		`{"roles":[{"role":"vision","model":"plain"}]}`:             400,
		`{"roles":[{"role":"vision","fallbacks":["plain"]}]}`:       400,
		`{"roles":[{"role":"coding","fallbacks":["nomic-embed"]}]}`: 400,
		`{"roles":[{"role":"coding","model":"plain"}]}`:             200,
	} {
		if code, b := save(body); code != want {
			t.Errorf("%s: %d %s", body, code, b)
		}
	}
	// A lineup from before: its other roles can still be changed, and the bad choice can be taken away.
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: "nomic-embed-text"}, {Role: roleVision, Model: "gone", Fallbacks: []string{"gone-too"}}}
	old := `{"role":"coding","model":"nomic-embed-text"},{"role":"vision","model":"gone","fallbacks":["gone-too"]}`
	if code, b := save(`{"roles":[` + old + `,{"role":"general","model":"plain"}]}`); code != 200 {
		t.Errorf("the other roles cannot be saved: %d %s", code, b)
	}
	if code, b := save(`{"roles":[{"role":"coding"},{"role":"vision"},{"role":"general","model":"plain"}]}`); code != 200 {
		t.Errorf("%d %s", code, b)
	}
}

// The log of model changes is one list for everyone. What a task is called is its owner's.
func TestPlacementLogNamesATaskOnlyToItsOwner(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{"t1": {ID: "t1", Title: "Quarterly figures for Dana", Owner: "u-dana"}}
	c.recordPlace(PlaceEvent{Node: "n", Action: "load", Model: "m", Task: "t1", Why: "for {task}"})
	c.place.mu.Lock()
	c.place.events = append(c.place.events, PlaceEvent{ID: "old", Node: "n", Action: "load", Model: "m", Why: `for task "Saved before this version"`})
	c.place.mu.Unlock()
	get := func(u *User) string {
		rr := httptest.NewRecorder()
		c.handleGetPlacement(rr, httptest.NewRequest("GET", "/api/placement", nil).WithContext(context.WithValue(t.Context(), userKey{}, u)))
		return rr.Body.String()
	}
	for _, u := range []*User{{ID: "u-dana", Role: roleUser}, {ID: "u-admin", Role: roleAdmin}} {
		if body := get(u); !strings.Contains(body, "Quarterly figures for Dana") {
			t.Errorf("%s does not see the title: %s", u.ID, body)
		}
	}
	body := get(&User{ID: "u-other", Role: roleUser})
	if strings.Contains(body, "Quarterly") || strings.Contains(body, "Saved before") || strings.Contains(body, "{task}") || !strings.Contains(body, "for a task") {
		t.Errorf("another person's view: %s", body)
	}
	if strings.Contains(body, `"t1"`) {
		t.Errorf("another person's view names the task's id: %s", body)
	}
}
