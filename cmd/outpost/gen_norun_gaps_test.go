package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

const crashModel = "flux1-schnell-q8"

// A crash of the picture program counts against the node: at once when it never made such a picture there, and only
// the second time in a row, for a shorter while, when it has.
func TestWhenACrashCountsAgainstANode(t *testing.T) {
	made := func(c *Controller) {
		c.gens.recs["old"] = &GenRec{ID: "old", Model: crashModel, Items: []*GenItem{{Status: "failed", Node: "n"}, {Status: "done", Node: "n"}}}
	}
	for name, tc := range map[string]struct {
		before func(*Controller)
		second func(*Controller) *GenRec // nil: one crash only
		counts bool
		until  time.Duration
	}{
		"the first picture there": {func(*Controller) {}, nil, true, sdNoRunFor},
		"it made one before":      {made, nil, false, 0},
		"another node made one": {func(c *Controller) {
			c.gens.recs["old"] = &GenRec{ID: "old", Model: crashModel, Items: []*GenItem{{Status: "done", Node: "x"}}}
		}, nil, true, sdNoRunFor},
		"it made one with another model": {func(c *Controller) { made(c); c.gens.recs["old"].Model = "other" }, nil, true, sdNoRunFor},
		"twice with the same request":    {made, func(*Controller) *GenRec { return &GenRec{ID: "g1", Model: crashModel} }, false, 0},
		"twice with two requests":        {made, func(*Controller) *GenRec { return &GenRec{ID: "g2", Model: crashModel} }, true, blockedFor},
		"another build in between": {made, func(c *Controller) *GenRec {
			c.nodes["n"].Hello.SDRuntime = &RuntimeInfo{Build: "b9"}
			return &GenRec{ID: "g2", Model: crashModel}
		}, false, 0},
		"a restart in between": {made, func(c *Controller) *GenRec {
			c.nodes["n"].Hello.RunID = "later"
			return &GenRec{ID: "g2", Model: crashModel}
		}, false, 0},
		"an update in between": {made, func(c *Controller) *GenRec {
			c.nodes["n"].Hello.AgentVersion = "9.9.9"
			return &GenRec{ID: "g2", Model: crashModel}
		}, false, 0},
		"another model in between": {made, func(*Controller) *GenRec { return &GenRec{ID: "g2", Model: "other"} }, true, sdNoRunFor},
	} {
		c := genController(t)
		tc.before(c)
		rec := &GenRec{ID: "g1", Model: crashModel}
		got := c.noteSDCrash("n", rec)
		if tc.second != nil {
			if got {
				t.Errorf("%s: the first crash counted", name)
			}
			rec = tc.second(c)
			got = c.noteSDCrash("n", rec)
		}
		h := c.nodes["n"].Hello
		if got != tc.counts || c.sdCrashesLocked("n", rec.Model, h) != tc.counts || c.sdCrashesLocked("x", rec.Model, h) || c.sdCrashesLocked("n", "third", h) {
			t.Errorf("%s: counts %v, want %v", name, got, tc.counts)
		}
		if left := time.Until(c.gens.noRun[sdCrashKey("n", rec.Model)].until); tc.counts && (left > tc.until || left < tc.until-time.Minute) {
			t.Errorf("%s: for %v, want %v", name, left, tc.until)
		}
	}
	c := genController(t)
	if c.noteSDCrash("gone", &GenRec{ID: "g", Model: crashModel}) || len(c.gens.noRun) != 0 {
		t.Error("a node that was removed is remembered")
	}
}

// What ends the mark of a crash: the same things as for a program that does not start.
func TestWhatEndsTheMarkOfACrash(t *testing.T) {
	for name, change := range map[string]func(*Controller, *Hello){
		"":                  func(*Controller, *Hello) {},
		"another build":     func(_ *Controller, h *Hello) { h.SDRuntime = &RuntimeInfo{Build: "b9"} },
		"no build any more": func(_ *Controller, h *Hello) { h.SDRuntime = nil },
		"a restart":         func(_ *Controller, h *Hello) { h.RunID = "later" },
		"an update":         func(_ *Controller, h *Hello) { h.AgentVersion = "9.9.9" },
		"the card is back":  func(c *Controller, _ *Hello) { c.forgetNoRunLocked("n") },
		"a day later": func(c *Controller, _ *Hello) {
			k := c.gens.noRun[sdCrashKey("n", crashModel)]
			k.until = time.Now().Add(-time.Second)
			c.gens.noRun[sdCrashKey("n", crashModel)] = k
		},
	} {
		c := genController(t)
		c.noteSDCrash("n", &GenRec{ID: "g1", Model: crashModel})
		c.gens.noRun["n2|x"] = sdNoRun{}
		change(c, c.nodes["n"].Hello)
		if got := c.sdCrashesLocked("n", crashModel, c.nodes["n"].Hello); got != (name == "") {
			t.Errorf("%q: marked %v", name, got)
		}
		if _, kept := c.gens.noRun["n2|x"]; !kept {
			t.Errorf("%q: the mark of another node went too", name)
		}
	}
	(&Controller{}).forgetNoRunLocked("n") // a card that is back before pictures were ever used
}

// Which nodes a picture may still wait for.
func TestWhichNodesAPictureMayWaitFor(t *testing.T) {
	def := imageModel(crashModel)
	for name, tc := range map[string]struct {
		change func(*Controller, *GenRec)
		not    string
		want   bool
	}{
		"a free node":           {func(*Controller, *GenRec) {}, "", true},
		"the node to leave out": {func(*Controller, *GenRec) {}, "n", false},
		"paused":                {func(c *Controller, _ *GenRec) { c.liveLocked("n").hb = &Heartbeat{Paused: true} }, "", true},
		"gone a moment ago": {func(c *Controller, _ *GenRec) {
			c.liveLocked("n").conn = nil
			c.liveLocked("n").lastSeen = time.Now().Add(-genBackSoon + time.Minute)
		}, "", true},
		"gone for a while": {func(c *Controller, _ *GenRec) {
			c.liveLocked("n").conn = nil
			c.liveLocked("n").lastSeen = time.Now().Add(-genBackSoon - time.Minute)
		}, "", false},
		"too little memory": {func(c *Controller, _ *GenRec) {
			c.nodes["n"].Hello.GPUs[0].VRAMBytes = 1 << 30
			c.nodes["n"].Hello.RAMBytes = 1 << 30
		}, "", false},
		"too old for pictures":      {func(c *Controller, _ *GenRec) { c.nodes["n"].Hello.Features = []string{"node.video"} }, "", false},
		"the program crashes there": {func(c *Controller, _ *GenRec) { c.noteSDCrash("n", &GenRec{ID: "g", Model: crashModel}) }, "", false},
	} {
		c := genController(t)
		rec := &GenRec{ID: "g1", Model: crashModel, Width: 512, Height: 512}
		tc.change(c, rec)
		if got := c.drawsElsewhere(rec, def, tc.not); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	// A video needs a node that knows videos.
	c := genController(t)
	vid := slices.IndexFunc(imageCatalog, func(d ImageModelDef) bool { return d.FPS > 0 })
	if vid < 0 {
		t.Skip("no video model in the catalog")
	}
	vdef := &imageCatalog[vid]
	c.nodes["n"].Hello.GPUs[0].VRAMBytes = 96 << 30
	rec := &GenRec{ID: "v", Model: vdef.ID, Width: 512, Height: 512, Frames: 17}
	if !c.drawsElsewhere(rec, vdef, "") {
		t.Fatal("a node that knows videos")
	}
	c.nodes["n"].Hello.Features = []string{"node.gen"}
	if c.drawsElsewhere(rec, vdef, "") {
		t.Error("a video waits for a node that has to be updated first")
	}
}

// Waiting pictures fail only when nothing but marked nodes is left, and pictures that are done stay done.
func TestHopelessPicturesFail(t *testing.T) {
	c := genController(t)
	c.nodes["n"].Name = "one"
	add := func(id, model, status string) *GenRec {
		r := &GenRec{ID: id, Model: model, Width: 512, Height: 512, Items: []*GenItem{{Status: "done"}, {Status: status}}}
		c.gens.recs[id] = r
		return r
	}
	waits, over, unknown := add("waits", crashModel, "queued"), add("over", crashModel, "failed"), add("unknown", "no-such-model", "queued")
	if got := c.failHopelessLocked(); got != nil || waits.Items[1].Status != "queued" {
		t.Fatalf("nothing is marked: %v", got)
	}
	c.noteSDCrash("n", &GenRec{ID: "g", Model: "other"}) // a mark that says nothing about this model
	if got := c.failHopelessLocked(); got != nil {
		t.Fatalf("another model's mark: %v", got)
	}
	c.gens.noRun = nil
	delete(c.gens.recs, "over")
	c.gens.recs = map[string]*GenRec{}
	c.noteSDCrash("n", &GenRec{ID: "g", Model: crashModel})
	c.gens.recs = map[string]*GenRec{"waits": waits, "over": over, "unknown": unknown}
	c.liveLocked("n").conn, c.liveLocked("n").lastSeen = nil, time.Now().Add(-time.Hour)
	if got := c.failHopelessLocked(); got != nil {
		t.Fatalf("the marked node is away: it waits, as always: %v", got)
	}
	c.liveLocked("n").conn = &nodeConn{}
	got := c.failHopelessLocked()
	if len(got) != 1 || got[0] != waits || waits.Items[0].Status != "done" || waits.Items[1].Status != "failed" || waits.Items[1].Error == "" {
		t.Fatalf("%v, %+v %+v", got, waits.Items[0], waits.Items[1])
	}
	if unknown.Items[1].Status != "queued" || over.Items[1].Error != "" {
		t.Errorf("%+v %+v", unknown.Items[1], over.Items[1])
	}
}

// Why no node can make a picture: every node is named, and what somebody can do something about comes first.
func TestWhyNoNodeCanDraw(t *testing.T) {
	small := GenNode{Name: "small", Online: true, Fit: fitNo, Why: "too small"}
	broken := GenNode{Name: "broken", Online: true, Why: "it crashed", noRun: true}
	brokenAway := GenNode{Name: "gone", Why: "offline", noRun: true}
	paused := GenNode{Name: "resting", Online: true, Paused: true, Why: "paused"}
	away := GenNode{Name: "away", Why: "offline"}
	busy := GenNode{Name: "busy", Online: true, Why: "busy"}
	for _, tc := range []struct {
		nodes []GenNode
		want  string
	}{
		{nil, "There are no nodes yet."}, {[]GenNode{small}, "Too small: small."}, {[]GenNode{brokenAway}, "Offline: gone."}, {[]GenNode{busy}, "Busy: busy."},
		{[]GenNode{small, broken}, "Too small: small. It crashed: broken."},
		{[]GenNode{broken, brokenAway}, "Offline: gone. It crashed: broken."},
		{[]GenNode{broken, paused}, "Paused: resting. It crashed: broken."},
		{[]GenNode{broken, away}, "Offline: away. It crashed: broken."},
		{[]GenNode{{Name: "tiny", Fit: fitNo, Paused: true, Why: "paused"}, broken}, "Paused: tiny. It crashed: broken."},
	} {
		if got := whyNoNode(tc.nodes); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.nodes, got, tc.want)
		}
	}
	inner := errors.New("inner")
	if err := fmt.Errorf("install: %w", sdNotHere{inner}); !isSDNotHere(err) || !errors.Is(err, inner) || isSDNotHere(inner) {
		t.Error("the cause of a failed install is lost")
	}
}
