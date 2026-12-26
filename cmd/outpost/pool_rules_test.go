package main

import (
	"strings"
	"testing"
	"time"
)

// The pool keeper's step, one line per rule of docs/pool-rules.md.
func TestPoolStep(t *testing.T) {
	due := poolLook{all: true, sinceTry: time.Hour} // nothing runs, every helper is there, no wait: to be tried
	with := func(change func(l *poolLook)) poolLook {
		l := due
		change(&l)
		return l
	}
	for name, tc := range map[string]struct {
		look poolLook
		want poolStep
	}{
		"nothing runs": {due, poolStepTry},
		"it answers":   {with(func(l *poolLook) { l.runs = true }), poolStepLeave},
		"it answers, and a node came back without its part":   {with(func(l *poolLook) { l.runs, l.back = true, true }), poolStepTry},
		"failed, and the main node is just back":              {with(func(l *poolLook) { l.failed, l.justBack, l.back = true, true, true }), poolStepLeave},
		"never failed, and the main node is just back":        {with(func(l *poolLook) { l.justBack, l.back = true, true }), poolStepTry},
		"another model answers, nothing changed":              {with(func(l *poolLook) { l.failed, l.rests = true, true }), poolStepLeave},
		"another model answers, a node is back, same as then": {with(func(l *poolLook) { l.failed, l.rests, l.back = true, true, true }), poolStepForget},
		"another model answers, something changed":            {with(func(l *poolLook) { l.failed, l.rests, l.changed = true, true, true }), poolStepTry},
		"another model answers, changed, a helper is away":    {with(func(l *poolLook) { l.failed, l.rests, l.changed, l.all = true, true, true, false }), poolStepLeave},
		"a helper is away":                                    {with(func(l *poolLook) { l.all = false }), poolStepLeave},
		"a helper is away, and a node came back":              {with(func(l *poolLook) { l.all, l.back = false, true }), poolStepLeave},
		"tried a moment ago":                                  {with(func(l *poolLook) { l.sinceTry = poolRetryFirst - time.Second }), poolStepLeave},
		"left alone after failures":                           {with(func(l *poolLook) { l.failed, l.untilNext = true, time.Minute }), poolStepLeave},
		"left alone, and a node came back":                    {with(func(l *poolLook) { l.failed, l.untilNext, l.back = true, time.Minute, true }), poolStepTry},
		"only a person can go on":                             {with(func(l *poolLook) { l.warning = "x" }), poolStepWarn},
		"another model answers, a try does no harm":           {with(func(l *poolLook) { l.failed, l.rests, l.harmless = true, true, true }), poolStepTry},
		"another model answers, a try does no harm, the wait": {with(func(l *poolLook) { l.failed, l.rests, l.harmless, l.untilNext = true, true, true, time.Minute }), poolStepLeave},
		"only a person can go on, and it is left alone":       {with(func(l *poolLook) { l.warning, l.untilNext = "x", time.Minute }), poolStepLeave},
		"only a person can go on, and it answers":             {with(func(l *poolLook) { l.warning, l.runs = "x", true }), poolStepLeave},
	} {
		if got := tc.look.step(); got != tc.want {
			t.Errorf("%s: step %d, want %d", name, got, tc.want)
		}
	}
}

// Nothing that was noted about a pool stays when it ends, and a new pool starts without the notes of the one before.
func TestPoolEndsWithItsNotes(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	c.mu.Lock()
	defer c.mu.Unlock()
	clean := func(what string) {
		t.Helper()
		n, lv := c.nodes["n1"], c.liveLocked("n1")
		if n.PoolGave != nil || lv.poolFails != 0 || !lv.poolNext.IsZero() || !lv.poolStale.IsZero() {
			t.Errorf("%s: notes of the old pool are left: gave %v, fails %d, next %v, stale %v", what, n.PoolGave, lv.poolFails, lv.poolNext, lv.poolStale)
		}
	}
	note := func() {
		n, lv := c.nodes["n1"], c.liveLocked("n1")
		n.Pool, n.LoadPrefs, n.PoolDue, n.PoolGave = []string{"n2"}, &ModelLoad{Name: "m"}, true, &poolGave{As: "then"}
		lv.poolFails, lv.poolNext, lv.poolStale, lv.poolBack = 3, time.Now().Add(time.Hour), time.Now(), time.Now()
	}
	note()
	if got := c.poolEndsLocked("n1"); len(got) != 1 || got[0] != "n2" {
		t.Errorf("the helpers to release: %v", got)
	}
	clean("ended")
	if n := c.nodes["n1"]; len(n.Pool) != 0 || n.PoolDue || n.LoadPrefs == nil {
		t.Errorf("after the end: pool %v, due %v, model %v (the model is the caller's to change)", n.Pool, n.PoolDue, n.LoadPrefs)
	}
	note()
	c.nodes["n2"].LoadPrefs = &ModelLoad{Name: "own"}
	if before := c.poolBeginsLocked("n1", []string{"n2"}); len(before) != 1 {
		t.Errorf("the helpers before: %v", before)
	}
	clean("begun anew")
	if n := c.nodes["n1"]; len(n.Pool) != 1 || !n.PoolDue || c.nodes["n2"].LoadPrefs != nil {
		t.Errorf("a new pool: %v, due %v; the helper is to run %v itself", n.Pool, n.PoolDue, c.nodes["n2"].LoadPrefs)
	}
	c.poolBeginsLocked("n1", nil)
	if n := c.nodes["n1"]; len(n.Pool) != 0 || n.PoolDue {
		t.Errorf("a load without helpers: pool %v, due %v", n.Pool, n.PoolDue)
	}
	if c.poolEndsLocked("nobody") != nil {
		t.Error("a node that is not there has no helpers")
	}
}

// The pool's own model, running without the pool, is not the pool at work; a node too old to say which it is, is believed.
func TestPlainCopyOfAPoolsModel(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	c.mu.Lock()
	defer c.mu.Unlock()
	on := true
	c.settings.PoolingEnabled = &on
	n := c.nodes["n1"]
	n.Pool, n.LoadPrefs, n.PoolGave = []string{"n2"}, &ModelLoad{Name: "m"}, &poolGave{}
	lv := c.liveLocked("n1")
	lv.conn = &nodeConn{}
	for name, tc := range map[string]struct {
		hb           Heartbeat
		says         bool
		plain, rests bool
	}{
		"the pool answers":                  {Heartbeat{LoadedModel: "m", InferenceRdy: true, LoadedPooled: true}, true, false, false},
		"the model answers without helpers": {Heartbeat{LoadedModel: "m", InferenceRdy: true}, true, true, true},
		"an old node, either":               {Heartbeat{LoadedModel: "m", InferenceRdy: true}, false, false, false},
		"another model answers":             {Heartbeat{LoadedModel: "x", InferenceRdy: true}, true, false, true},
		"nothing runs":                      {Heartbeat{}, true, false, false},
	} {
		n.Hello = &Hello{}
		if tc.says {
			n.Hello.Features = []string{featSaysPooled}
		}
		lv.hb = &tc.hb
		if got := c.plainCopyLocked("n1"); got != tc.plain {
			t.Errorf("%s: a plain copy: %v", name, got)
		}
		if got := c.poolRestsLocked("n1"); got != tc.rests {
			t.Errorf("%s: the pool rests: %v", name, got)
		}
		if got, want := c.poolAnswersLocked("n1"), tc.hb.LoadedModel == "m" && !tc.plain; got != want {
			t.Errorf("%s: the pool answers: %v", name, got)
		}
	}
}

// A helper that is back while its program ran on leaves a whole pool alone, and is the reason to try a failed one at once.
func TestHelperBackInTheSameRun(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes["n1"]
	n.Pool, n.LoadPrefs = []string{"n2"}, &ModelLoad{Name: "m"}
	stale := func() bool {
		defer func() { c.liveLocked("n1").poolStale = time.Time{} }()
		return !c.liveLocked("n1").poolStale.IsZero()
	}
	c.poolNodeBackLocked("n2", true, true, "")
	if stale() {
		t.Error("a whole pool is to be loaded again because a helper's connection dropped")
	}
	n.PoolGave = &poolGave{}
	c.poolNodeBackLocked("n2", true, true, "")
	if !stale() {
		t.Error("a pool that failed is not tried when its helper is back")
	}
	n.PoolGave = nil
	c.poolNodeBackLocked("n2", false, true, "")
	if !stale() {
		t.Error("a helper whose program started anew: the pool is not loaded again")
	}
	c.poolNodeBackLocked("n2", true, false, "")
	if stale() {
		t.Error("a new controller loads a whole pool again")
	}
	n.PoolDue = true
	c.poolNodeBackLocked("n2", true, false, "")
	if !stale() {
		t.Error("a new controller leaves a pool that was not whole")
	}
}

// A pool whose model is gone from the library and from the node is not tried: only a person can go on.
func TestPoolOfADeletedLibraryModel(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes["n1"]
	n.Pool, n.LoadPrefs, n.Hello, c.nodes["n2"].Hello = []string{"n2"}, &ModelLoad{Name: "m"}, gapPoolHello(), gapPoolHello()
	n.Hello.Models = []ModelInfo{{Name: "m"}}
	c.liveLocked("n1").conn = &nodeConn{}
	if l := c.poolLookLocked("n1", time.Time{}, ""); l.warning != "" {
		t.Errorf("the node has the model: %q", l.warning)
	}
	n.Hello.Models = nil
	if l := c.poolLookLocked("n1", time.Time{}, ""); !strings.Contains(l.warning, "not in the library") || l.step() == poolStepTry {
		t.Errorf("the model is nowhere: warning %q, step %d", l.warning, l.step())
	}
	c.models["m"] = &ModelRec{Name: "m"}
	if l := c.poolLookLocked("n1", time.Time{}, ""); l.warning != "" {
		t.Errorf("the library has the model: %q", l.warning)
	}
}
