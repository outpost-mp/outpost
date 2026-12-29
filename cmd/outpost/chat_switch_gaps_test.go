package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Tests for model switching in chats that mutation testing (testing/mutate) showed were missing: which models may be
// removed, which node is picked, what the card says and what the answer's note says.

func smallestVision() *CatalogEntry {
	var vis *CatalogEntry
	cat := catalogNow()
	for i := range cat {
		if cat[i].MMProj != "" && (vis == nil || cat[i].Bytes < vis.Bytes) {
			vis = &cat[i]
		}
	}
	return vis
}

// tightCtl is a controller whose one node has two coding models and just too little room for the smallest vision model.
func tightCtl(t *testing.T) *Controller {
	t.Helper()
	h := bigCPU()
	h.ModelsFreeBytes = uint64(smallestVision().Bytes - 1<<20)
	c := switchCtl(h, "")
	c.dataDir = t.TempDir()
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	for _, id := range []string{"qwen2.5-coder-3b-q4km", "qwen2.5-coder-7b-q4km"} {
		libModel(c, id, false)
		h.Models = append(h.Models, ModelInfo{Name: id, Bytes: catalogEntry(id).Bytes})
	}
	return c
}

func shortAsk(t *testing.T, download, other time.Duration) {
	t.Helper()
	d, o := chatAskDownload, chatAskOther
	chatAskDownload, chatAskOther = download, other
	t.Cleanup(func() { chatAskDownload, chatAskOther = d, o })
}

func pictureHist() []ChatMessage {
	return []ChatMessage{{Role: "system"}, {Role: "user", Content: "what is in this picture?", Images: []string{"data:image/png;base64,AA=="}}}
}

func TestModelsUsedBeforeARestartAreNotRemoved(t *testing.T) {
	c := tightCtl(t)
	if p, why := c.planChatLoadWith(needVision, false); p == nil || len(p.Removals) != 1 {
		t.Fatalf("the rig should need one removal: %+v %s", p, why)
	}
	// What the controller remembered in memory is gone after a restart; the saved times are not.
	use := c.useStore()
	use.mu.Lock()
	for _, m := range c.nodes["n"].Hello.Models {
		use.Nodes["n|"+m.Name] = time.Now().Add(-23 * time.Hour)
	}
	use.mu.Unlock()
	if p, _ := c.planChatLoadWith(needVision, false); p != nil {
		t.Errorf("a model used 23 hours ago would be removed: %s", names(p.Removals))
	}
	use.mu.Lock()
	for k := range use.Nodes {
		use.Nodes[k] = time.Now().Add(-25 * time.Hour)
	}
	use.Nodes["n|qwen2.5-coder-7b-q4km"] = time.Now().Add(-26 * time.Hour)
	use.mu.Unlock()
	p, _ := c.planChatLoadWith(needVision, false)
	if p == nil || names(p.Removals) != "qwen2.5-coder-7b-q4km" {
		t.Fatalf("the one unused longest goes first: %+v", p)
	}
	if r := p.Removals[0]; !r.Restorable || r.Label != c.models[r.Name].Label || r.Kind != needCoding {
		t.Errorf("the card is told %+v", r)
	}
}

func TestWhatMayBeRemovedForRoom(t *testing.T) {
	c := tightCtl(t)
	n, hb := c.nodes["n"], c.peekLiveLocked("n").hb
	cand := func(name string) evictCand {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, e := range c.evictCandsLocked("n", n, hb) {
			if e.Name == name {
				return e
			}
		}
		t.Fatalf("%s is not listed", name)
		return evictCand{}
	}
	const a, b = "qwen2.5-coder-3b-q4km", "qwen2.5-coder-7b-q4km"
	hb.LoadedModel = a
	if !cand(a).Protected || cand(b).Protected {
		t.Error("the loaded model, and only that, is protected")
	}
	hb.LoadedModel = ""
	c.models[a].Status = "downloading"
	c.models[b].Storage = "direct"
	if cand(a).Restorable || cand(b).Restorable {
		t.Error("a half-downloaded copy, or none on the controller, cannot be copied back")
	}
	n.Hello.Models = append(n.Hello.Models, ModelInfo{Name: "stray", Bytes: 5 * gb})
	if !cand("stray").Protected {
		t.Error("a file the controller does not know may be the only copy")
	}
}

func TestPickEvictionsOrder(t *testing.T) {
	now := time.Now()
	with := func(e evictCand, change func(*evictCand)) evictCand { change(&e); return e }
	for _, tc := range []struct {
		what  string
		cands []evictCand
		need  int64
		max   int
		want  string
	}{
		{"what can be copied back before what was used longer ago", []evictCand{with(ec("lost", needCoding, 9, false), func(e *evictCand) { e.Last = now.Add(-time.Hour) }), with(ec("back", needCoding, 5, true), func(e *evictCand) { e.Last = now })}, 5, 1, "back"},
		{"the older before the bigger", []evictCand{with(ec("big", needCoding, 9, true), func(e *evictCand) { e.Last = now }), with(ec("old", needCoding, 5, true), func(e *evictCand) { e.Last = now.Add(-time.Hour) })}, 5, 1, "old"},
		{"the bigger when all else is equal", []evictCand{ec("a", needCoding, 5, true), ec("b", needCoding, 9, true)}, 5, 1, "b"},
		{"the count of a type drops as its models go", []evictCand{ec("c1", needCoding, 5, false), ec("c2", needCoding, 5, false), ec("c3", needCoding, 5, false), ec("g1", needGeneral, 5, true), ec("g2", needGeneral, 5, true)}, 10, 2, "c1,g1"},
		{"counted, but never offered", []evictCand{with(ec("keep", needCoding, 9, true), func(e *evictCand) { e.CountedOnly = true }), ec("go", needCoding, 5, false)}, 5, 1, "go"},
	} {
		rm, ok := pickEvictions(tc.cands, tc.need*gb, 0, tc.max)
		if !ok || names(rm) != tc.want {
			t.Errorf("%s: %s (%v), want %s", tc.what, names(rm), ok, tc.want)
		}
	}
	if rm, ok := pickEvictions([]evictCand{ec("only", needCoding, 5, true), ec("g", needGeneral, 5, true), ec("g2", needGeneral, 5, true)}, 10*gb, 0, 2); ok {
		t.Errorf("one of each kind has to stay: %s", names(rm))
	}
	if rm, ok := pickEvictions([]evictCand{ec("a", needCoding, 5, true), ec("b", needCoding, 5, true)}, 5*gb, 5*gb, 2); !ok || rm != nil {
		t.Errorf("a model that fits exactly needs nothing removed: %s", names(rm))
	}
}

func TestDailyLimitOnRemovals(t *testing.T) {
	c := tightCtl(t)
	for i := 0; i < chatRemovalsToday; i++ {
		if p, _ := c.planChatLoadWith(needVision, false); p == nil {
			t.Fatalf("refused after %d removals", i)
		}
		c.chatSw.noteRemoval("n")
	}
	if p, _ := c.planChatLoadWith(needVision, false); p != nil {
		t.Error("a node lost more models in a day than the limit")
	}
	time.Sleep(50 * time.Millisecond) // longer than a step of the clock of Windows
	if got := c.chatSw.removalsSince("n", time.Millisecond); got != 0 {
		t.Errorf("old removals are counted: %d", got)
	}
}

func TestWhichNodeSwitches(t *testing.T) {
	const id = "qwen2.5-coder-7b-q4km"
	mk := func(ids ...string) *Controller {
		c := switchCtl(bigCPU(), "")
		c.dataDir = t.TempDir()
		for _, n := range ids {
			c.nodes[n] = &NodeRec{ID: n, Name: n, Hello: bigCPU(), ChatSwitch: bp(true)}
			c.liveLocked(n).conn, c.liveLocked(n).hb = &nodeConn{}, &Heartbeat{InferenceRdy: true}
		}
		c.nodes["n"].Name = "n"
		return c
	}
	// The node that has the model on its disk beats one that must download, whichever the map gives first.
	c := mk("b", "c")
	libModel(c, id, true)
	c.nodes["b"].Hello.Models = []ModelInfo{{Name: id, Bytes: catalogEntry(id).Bytes}}
	for i := 0; i < 8; i++ {
		if p, _ := c.planChatLoadWith(needCoding, false); p == nil || p.Node != "b" || p.Download || p.NodeName != "b" {
			t.Fatalf("picked %+v", p)
		}
	}
	// Why a node is passed over.
	for what, tc := range map[string]struct {
		change func(c *Controller)
		why    string
	}{
		"offline":        {func(c *Controller) { c.peekLiveLocked("n").conn = nil }, whyNoOptIn},
		"no heartbeat":   {func(c *Controller) { c.peekLiveLocked("n").hb = nil }, "busy"},
		"paused":         {func(c *Controller) { c.peekLiveLocked("n").hb.Paused = true }, "busy"},
		"being set up":   {func(c *Controller) { c.pipelines["n"] = &pipeline{} }, "busy"},
		"working":        {func(c *Controller) { setReserved(c, map[string]int{"n": 1}) }, "busy"},
		"pooled":         {func(c *Controller) { c.nodes["n"].Pool = []string{"x"} }, "busy"},
		"loading":        {func(c *Controller) { setPlacing(c, map[string]*placing{"n": {}}) }, "busy"},
		"API load":       {func(c *Controller) { c.apiLoads = map[string]*apiLoad{"m": {node: "n"}} }, "busy"},
		"just switched":  {func(c *Controller) { c.peekLiveLocked("n").hb.LoadedModel = "x"; c.chatSw.noteSwitch("n") }, "a moment ago"},
		"not opted in":   {func(c *Controller) { c.nodes["n"].ChatSwitch = bp(false) }, whyNoOptIn},
		"nothing fits":   {func(c *Controller) { c.nodes["n"].Hello.RAMBytes = 1 << 20 }, "fits that node"},
		"no hello":       {func(c *Controller) { c.nodes["n"].Hello = nil }, whyNoOptIn},
		"too small disk": {func(c *Controller) { c.nodes["n"].Hello.ModelsFreeBytes = 1 }, "not enough room"},
	} {
		c := mk()
		if c.pipelines == nil {
			c.pipelines = map[string]*pipeline{}
		}
		tc.change(c)
		if p, why := c.planChatLoadWith(needCoding, false); p != nil || !strings.Contains(why, tc.why) {
			t.Errorf("%s: %+v, %q", what, p, why)
		}
	}
	// A switch some time ago, or on a node whose model is gone again, is no reason to wait.
	c = mk()
	c.chatSw.noteSwitch("n")
	if p, why := c.planChatLoadWith(needCoding, false); p == nil {
		t.Errorf("a node with nothing loaded has nothing to protect: %s", why)
	}
	c.peekLiveLocked("n").hb.LoadedModel = "x"
	c.chatSw.switched["n"] = time.Now().Add(-chatSwitchCool - time.Second)
	if p, why := c.planChatLoadWith(needCoding, false); p == nil || p.Prev != "x" {
		t.Errorf("after the pause: %+v %s", p, why)
	}
	// Offering to turn it on, with nobody online, says so.
	c = mk()
	c.peekLiveLocked("n").conn = nil
	if _, why := c.planChatLoadWith(needCoding, true); why != "no online node can load a model for this" {
		t.Errorf("the reason: %q", why)
	}
	if c.anySwitchNode() || c.canOfferSwitch(needCoding) {
		t.Error("an offline node was offered")
	}
	if c = mk(); !c.anySwitchNode() || !c.canOfferSwitch(needCoding) {
		t.Error("the online node was not offered")
	}
}

func TestWhichModelIsPicked(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir()
	first, _ := c.planChatLoadWith(needCoding, false)
	if first == nil || !catalogEntry(first.Model).Coding {
		t.Fatalf("a coding model: %+v", first)
	}
	// The best one does not fit on the disk: the best that does is taken, not a removal or a refusal.
	c.nodes["n"].Hello.ModelsFreeBytes = uint64(first.Bytes - 1)
	if p, why := c.planChatLoadWith(needCoding, false); p == nil || p.Model == first.Model || len(p.Removals) != 0 || p.Bytes >= first.Bytes {
		t.Errorf("with a little less room: %+v %s", p, why)
	}
	c.nodes["n"].Hello.ModelsFreeBytes = uint64(first.Bytes)
	if p, _ := c.planChatLoadWith(needCoding, false); p == nil || p.Model != first.Model {
		t.Errorf("a model that fits to the byte: %+v", p)
	}
	// A model that is not in the catalog is never picked for coding by itself, however it is named.
	c.models["my-model"] = &ModelRec{Name: "my-model", Status: "ready", Storage: "controller", BytesTotal: gb, HFFiles: []string{"x.gguf"}}
	c.nodes["n"].Hello.Models = []ModelInfo{{Name: "my-model", Bytes: gb}}
	if p, _ := c.planChatLoadWith(needCoding, false); p == nil || p.Model == "my-model" {
		t.Errorf("an unknown model for coding: %+v", p)
	}
	if p, _ := c.planChatLoadFor(needVision, "qwen2.5-coder-7b-q4km", false, false); p != nil {
		t.Errorf("a pinned model that cannot see: %+v", p)
	}
	if p, _ := c.planChatLoadFor(needVision, "qwen2.5-coder-7b-q4km", true, false); p == nil || p.Model != "qwen2.5-coder-7b-q4km" {
		t.Errorf("a fallback need not suit: %+v", p)
	}
}

func TestModelKinds(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.models["eyes"] = &ModelRec{Name: "eyes", HFFiles: []string{"m.gguf", "mmproj-m.gguf"}}
	c.models["plain"] = &ModelRec{Name: "plain", HFFiles: []string{"m.gguf"}}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.modelSuitsLocked(needVision, "eyes") || c.modelSuitsLocked(needVision, "plain") || c.modelKindLocked("eyes") != needVision {
		t.Error("an own model with a picture reader can see")
	}
	for _, s := range []string{needCoding, needVision, needGeneral} {
		if !validNeed(s) {
			t.Errorf("%s refused", s)
		}
	}
	if validNeed("") || validNeed("poetry") {
		t.Error("a need that does not exist was accepted")
	}
}

// The card says what would happen, for how long it waits and what it does when nobody answers.
func TestSwitchCard(t *testing.T) {
	shortAsk(t, 10*time.Second, 30*time.Second)
	c := tightCtl(t)
	c.peekLiveLocked("n").hb.LoadedModel = "qwen2.5-coder-3b-q4km"
	h := c.nodes["n"].Hello
	const other = "qwen2.5-coder-14b-q4km"
	if catalogEntry(other) == nil {
		t.Skip("the catalog changed")
	}
	libModel(c, other, false)
	h.Models = append(h.Models, ModelInfo{Name: other, Bytes: catalogEntry(other).Bytes})
	var loads []string
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error { loads = append(loads, p.Model+" "+p.Why); return nil }
	run := func(answer string) (ChatPrompt, string, *ChatMsg) {
		t.Helper()
		loads = nil
		type res struct {
			note  string
			abort *ChatMsg
		}
		done := make(chan res, 1)
		go func() {
			_, note, abort := c.chatSwitch(context.Background(), "c1", "auto", pictureHist())
			done <- res{note, abort}
		}()
		waitChatQuestion(t, c, "c1")
		ch := c.chats["c1"]
		var p ChatPrompt
		for i := 0; ; i++ { // the card goes up just after its answer can be taken
			ch.mu.Lock()
			if ch.Prompt != nil {
				p = *ch.Prompt
			}
			ch.mu.Unlock()
			if p.State != "" || i > 3000 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		c.chatSw.mu.Lock()
		c.chatSw.prompts["c1"].ans <- answer
		c.chatSw.mu.Unlock()
		r := <-done
		ch.mu.Lock()
		defer ch.mu.Unlock()
		if ch.Prompt != nil {
			t.Errorf("after %s the card stayed up: %+v", answer, ch.Prompt)
		}
		return p, r.note, r.abort
	}
	left := func(p ChatPrompt) time.Duration { return time.Until(time.UnixMilli(p.Deadline)) }

	p, note, abort := run("loaded")
	if p.State != "ask" || !p.Download || len(p.Removals) == 0 || p.AutoGo || p.Seconds != 30 || left(p) < 20*time.Second || left(p) > 31*time.Second || p.Bytes == 0 || p.Loaded == "" || p.Need != needVision {
		t.Errorf("a card with removals: %+v", p)
	}
	if !strings.Contains(note, "needs your OK") || abort != nil || len(loads) != 0 {
		t.Errorf("use the loaded one: %q %v %v", note, abort, loads)
	}
	if _, note, abort = run("cancel"); note != "" || abort == nil || abort.Error != "Cancelled. Nothing was changed on the node." || len(loads) != 0 {
		t.Errorf("cancelled: %q %+v %v", note, abort, loads)
	}
	if _, note, _ = run("go"); !strings.HasPrefix(note, "Loaded "+p.Label+" on ") || len(loads) != 1 || !strings.Contains(loads[0], "for a vision chat message") {
		t.Errorf("go ahead: %q %v", note, loads)
	}
	// Room enough: a plain download goes ahead by itself, after the shorter wait.
	h.ModelsFreeBytes = 500 * tgb
	small, _ := c.planChatLoadWith(needVision, false)
	if small.Bytes < chatAutoGoBytes {
		if p, _, _ = run("loaded"); !p.AutoGo || p.Seconds != 10 || left(p) > 11*time.Second || len(p.Removals) != 0 {
			t.Errorf("a card for a plain download: %+v", p)
		}
	}
}

// What the answer's note says when nothing could be switched, and what a failed load leaves.
func TestSwitchNotes(t *testing.T) {
	shortAsk(t, time.Minute, time.Minute) // a card would hang the test
	code := []ChatMessage{{Role: "system"}, {Role: "user", Content: "fix the bug in main.go"}}
	ctl := func() *Controller {
		c := switchCtl(bigCPU(), "")
		c.dataDir = t.TempDir()
		c.settings.Placement, c.settings.PlacementAutoGB = placeAuto, 1000
		c.chats = map[string]*Chat{"c1": {ID: "c1"}}
		return c
	}
	say := func(c *Controller, ctx context.Context) (string, *ChatMsg) {
		_, note, abort := c.chatSwitch(ctx, "c1", "auto", code)
		if p := c.chats["c1"].Prompt; p != nil {
			t.Errorf("a card stayed up: %+v", p)
		}
		return note, abort
	}
	c := ctl()
	c.nodes["n"].ChatSwitch = bp(false)
	if note, _ := say(c, t.Context()); !strings.Contains(note, "every node is set to Manual model control") {
		t.Errorf("manual: %q", note)
	}
	c = ctl()
	setReserved(c, map[string]int{"n": 1})
	if note, _ := say(c, t.Context()); note != "Wanted a coding model; none is loaded and the nodes that allow switching are busy." {
		t.Errorf("busy: %q", note)
	}
	c = ctl()
	var working []ChatPrompt
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error {
		working = append(working, *c.chats["c1"].Prompt)
		return errors.New("out of memory")
	}
	note, abort := say(c, t.Context())
	if abort != nil || !strings.HasPrefix(note, "Could not load ") || !strings.HasSuffix(note, "(out of memory); answered with the loaded model.") {
		t.Errorf("failed: %q %v", note, abort)
	}
	if len(working) != 1 || working[0].State != "working" || !strings.HasPrefix(working[0].Text, "Downloading ") || working[0].Bytes == 0 || !working[0].Download {
		t.Errorf("shown while loading: %+v", working)
	}
	if placingCount(c) != 0 {
		t.Error("the node stays claimed after a failed load")
	}
	c = ctl()
	ctx, cancel := context.WithCancel(t.Context())
	c.loadStub = func(context.Context, *chatLoadPlan) error { cancel(); return ctx.Err() }
	if note, abort := say(c, ctx); note != "" || abort == nil || abort.Error != "stopped" {
		t.Errorf("stopped: %q %+v", note, abort)
	}
	// A download over the limit asks even in automatic mode; one of exactly the limit does not.
	c = ctl()
	plan, _ := c.planChatLoadWith(needCoding, false)
	loaded := 0
	c.loadStub = func(context.Context, *chatLoadPlan) error { loaded++; return nil }
	c.settings.PlacementAutoGB = int(plan.Bytes>>30) - 1
	if c.settings.PlacementAutoGB > 0 {
		shortAsk(t, time.Millisecond, time.Millisecond)
		c.chats["c1"].needOverride = ""
		if note, _ := say(c, t.Context()); plan.Bytes >= chatAutoGoBytes && (loaded != 0 || !strings.Contains(note, "needs your OK")) {
			t.Errorf("over the limit: %d loads, %q", loaded, note)
		}
	}
}

// The role's own model fails to load: its fallbacks are tried in order, once each, and the note says it all.
func TestRoleFallbacks(t *testing.T) {
	code := []ChatMessage{{Role: "system"}, {Role: "user", Content: "fix the bug in main.go"}}
	const pinned, second, third = "qwen2.5-coder-14b-q4km", "qwen2.5-coder-7b-q4km", "qwen2.5-coder-3b-q4km"
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir()
	c.settings.Placement, c.settings.PlacementAutoGB = placeAuto, 1000
	c.settings.Roles = []RoleCfg{{Role: needCoding, Model: pinned, Fallbacks: []string{second, third}}}
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	for _, id := range []string{pinned, second, third} {
		libModel(c, id, false)
		c.nodes["n"].Hello.Models = append(c.nodes["n"].Hello.Models, ModelInfo{Name: id, Bytes: catalogEntry(id).Bytes})
	}
	var tried []string
	var why string
	fails := map[string]bool{pinned: true, second: true}
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error {
		tried, why = append(tried, p.Model), p.Why
		if pr := c.chats["c1"].Prompt; pr == nil || pr.State != "working" || pr.Model != p.Model || len(tried) > 1 && !strings.Contains(pr.Text, "loading its fallback") {
			t.Errorf("shown while loading %s: %+v", p.Model, pr)
		}
		if fails[p.Model] {
			return fmt.Errorf("no")
		}
		return nil
	}
	_, note, _ := c.chatSwitch(t.Context(), "c1", "auto", code)
	if got := strings.Join(tried, " "); got != pinned+" "+second+" "+third {
		t.Fatalf("tried %s", got)
	}
	l := func(id string) string { return firstNonEmpty(c.models[id].Label, id) }
	node := c.nodeLabel("n")
	if want := fmt.Sprintf("Could not load %s on %s (no), nor its fallback %s on %s (no), so its fallback %s was loaded on %s for this coding message.", l(pinned), node, l(second), node, l(third), node); note != want {
		t.Errorf("note %q\nwant %q", note, want)
	}
	if !strings.Contains(why, "fallback: "+l(pinned)+" failed to load") {
		t.Errorf("logged as %q", why)
	}
	if c.chats["c1"].Prompt != nil {
		t.Error("the progress line stayed")
	}
	// None loads: every one was tried once, then the loaded model answers.
	tried, fails = nil, map[string]bool{pinned: true, second: true, third: true}
	for _, e := range catalogNow() {
		fails[e.ID] = true
	}
	_, note, abort := c.chatSwitch(t.Context(), "c1", "auto", code)
	seen := map[string]int{}
	for _, m := range tried {
		seen[m]++
		if seen[m] > 1 {
			t.Errorf("%s was tried again: %v", m, tried)
		}
	}
	if abort != nil || !strings.HasSuffix(note, "; answered with the loaded model.") || len(tried) < 3 {
		t.Errorf("all fail: %q after %v", note, tried)
	}
	// Stopped while the fallback loads.
	ctx, cancel := context.WithCancel(t.Context())
	tried, fails = nil, map[string]bool{pinned: true}
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error {
		if tried = append(tried, p.Model); len(tried) == 2 {
			cancel()
		}
		return errors.New("no")
	}
	if _, note, abort = c.chatSwitch(ctx, "c1", "auto", code); abort == nil || abort.Error != "stopped" || len(tried) != 2 {
		t.Errorf("stopped in a fallback: %q %+v %v", note, abort, tried)
	}
	// The pinned model cannot be placed at all: the fallback is loaded and the note says why.
	c.nodes["n"].Hello.RAMBytes = uint64(catalogEntry(second).Bytes + 6*gb)
	c.settings.Roles[0].Model = "no-such-model"
	c.loadStub = func(_ context.Context, p *chatLoadPlan) error { why = p.Why; return nil }
	if _, note, _ = c.chatSwitch(t.Context(), "c1", "auto", code); !strings.HasPrefix(note, "Loaded the fallback ") || !strings.Contains(note, "no-such-model could not be placed (") || !strings.Contains(why, ", fallback: no-such-model could not be placed") {
		t.Errorf("not placed: %q, logged %q", note, why)
	}
}

func TestAllowingANodeToSwitch(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	c.dataDir = t.TempDir()
	for _, id := range []string{"b", "off"} {
		c.nodes[id] = &NodeRec{ID: id, Name: id, Hello: bigCPU(), ChatSwitch: bp(false)}
	}
	c.nodes["n"].ChatSwitch = bp(false)
	c.liveLocked("n").conn, c.liveLocked("b").conn = &nodeConn{}, &nodeConn{}
	on := func() string {
		s := ""
		for _, id := range []string{"n", "b", "off"} {
			if c.nodes[id].chatSwitchOn() {
				s += id + " "
			}
		}
		return s
	}
	c.setChatSwitch("b")
	if on() != "b " {
		t.Errorf("one node: %q", on())
	}
	c.setChatSwitch("")
	if on() != "n b " {
		t.Errorf("every online node: %q", on())
	}
	saved := &Controller{dataDir: c.dataDir, nodes: map[string]*NodeRec{}}
	if err := saved.loadNodes(); err != nil {
		t.Fatal(err)
	}
	if saved.nodes["b"] == nil || !saved.nodes["b"].chatSwitchOn() || saved.nodes["off"].chatSwitchOn() {
		t.Error("the choice is lost at a restart")
	}
}

func TestPromptAnswerMustBeForTheOpenCard(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	ch := &Chat{ID: "c1", Prompt: &ChatPrompt{State: "action", ID: "card2"}}
	c.chats = map[string]*Chat{"c1": ch}
	ans := make(chan string, 1)
	c.chatSw.prompts = map[string]openCard{"c1": {"card2", ans}}
	post := func(body string) int {
		r := httptest.NewRequest("POST", "/api/chats/c1/prompt", strings.NewReader(body))
		r.SetPathValue("id", "c1")
		w := httptest.NewRecorder()
		c.handleChatPrompt(w, r)
		if w.Body.Len() == 0 {
			t.Errorf("%s: no body", body)
		}
		return w.Code
	}
	for body, want := range map[string]int{`{`: 400, `{"action":"yes","id":"card1"}`: 409, `{"action":"yes"}`: 409} {
		if got := post(body); got != want {
			t.Errorf("%s: %d, want %d", body, got, want)
		}
	}
	if len(ans) != 0 {
		t.Fatal("a click on an old card approved a new one")
	}
	if post(`{"action":"yes","id":"card2"}`) != 200 || <-ans != "yes" {
		t.Error("the open card could not be answered")
	}
	for _, p := range []*ChatPrompt{nil, {State: "ask", ID: "card2"}, {State: "action"}} {
		ch.Prompt = p
		if post(`{"action":"always","id":"card2"}`) != http.StatusConflict || post(`{"action":"always","id":""}`) != http.StatusConflict {
			t.Errorf("%+v took an answer meant for an action card", p)
		}
	}
}
