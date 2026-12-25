package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// midUpdate is a cluster in the middle of an update: nodes a, b and c serve the model m; p with its helper q serves big.
func midUpdate(t *testing.T) (*Controller, *rolloutRun) {
	t.Helper()
	on := true
	c := &Controller{dataDir: t.TempDir(), jobs: map[string]*JobRec{}, nodes: map[string]*NodeRec{}, pipelines: map[string]*pipeline{}, models: map[string]*ModelRec{}}
	c.settings.PoolingEnabled = &on
	for _, id := range []string{"a", "b", "c", "p", "q"} {
		c.nodes[id] = &NodeRec{ID: id, Name: "node-" + id, Hello: &Hello{OS: "linux", Arch: "amd64", AgentVersion: "1.0.0"}}
		lv := c.liveLocked(id)
		lv.conn, lv.hb = &nodeConn{}, &Heartbeat{InferenceRdy: true, LoadedModel: "m", recv: time.Now()}
	}
	c.nodes["p"].Pool = []string{"q"}
	c.nodes["p"].LoadPrefs = &ModelLoad{Name: "big"}
	c.liveLocked("p").hb.LoadedModel = "big"
	c.liveLocked("q").hb = &Heartbeat{recv: time.Now()}
	return c, &rolloutRun{total: 5, version: map[string]string{"linux-amd64": "2.0.0"}, serves: map[string]string{"a": "m", "b": "m", "c": "m", "p": "big"},
		touched: map[string]bool{}, pools: map[string]bool{"p": true}, failing: map[string]bool{}, gaveUp: map[string]bool{}, tested: map[string]string{},
		groups: map[string][]string{"linux-amd64": {"a", "b", "c", "p", "q"}}}
}

// The model that calls reach on a node now: none while it is away, paused, loading, updating or its pool is set up again.
func TestWhatANodeServesDuringAnUpdate(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(c *Controller)
		a, p   string
	}{
		"as it is":       {func(*Controller) {}, "m", "big"},
		"offline":        {func(c *Controller) { c.liveLocked("a").conn = nil }, "", "big"},
		"no report yet":  {func(c *Controller) { c.liveLocked("a").hb = nil }, "", "big"},
		"paused":         {func(c *Controller) { c.liveLocked("a").hb.Paused = true }, "", "big"},
		"not ready":      {func(c *Controller) { c.liveLocked("a").hb.InferenceRdy = false }, "", "big"},
		"being loaded":   {func(c *Controller) { c.pipelines["a"] = &pipeline{} }, "", "big"},
		"being released": {func(c *Controller) { c.pipelines["a"] = &pipeline{release: true} }, "m", "big"},
		"downloading": {func(c *Controller) {
			c.liveLocked("a").update = &UpdateStatus{State: "downloading", Updated: time.Now()}
		}, "", "big"},
		"an update failed": {func(c *Controller) { c.liveLocked("a").update = &UpdateStatus{State: "failed", Updated: time.Now()} }, "m", "big"},
		"an update that was forgotten": {func(c *Controller) {
			c.liveLocked("a").update = &UpdateStatus{State: "sent", Updated: time.Now().Add(-11 * time.Minute)}
		}, "m", "big"},
		"a helper came back": {func(c *Controller) { c.liveLocked("p").poolStale, c.liveLocked("a").poolStale = time.Now(), time.Now() }, "m", ""},
		"a helper came back, pooling off": {func(c *Controller) {
			c.liveLocked("p").poolStale = time.Now()
			c.settings.PoolingEnabled = nil
		}, "m", "big"},
	} {
		c, _ := midUpdate(t)
		tc.change(c)
		if a, p := c.servesNowLocked("a"), c.servesNowLocked("p"); a != tc.a || p != tc.p {
			t.Errorf("%s: %q and %q, want %q and %q", name, a, p, tc.a, tc.p)
		}
	}
}

// No wave takes the last copy of a model whose other copies are only away for their own restart, and a pool goes as one.
func TestWhoIsInTheNextWave(t *testing.T) {
	queue := []string{"a", "b", "c", "p", "q"}
	away := func(c *Controller, run *rolloutRun, ids ...string) {
		for _, id := range ids {
			c.liveLocked(id).conn, run.touched[id] = nil, true
		}
	}
	for name, tc := range map[string]struct {
		change     func(c *Controller, run *rolloutRun)
		queue      []string
		size       int
		wave, rest []string
		why        map[string]string
	}{
		"two of three copies":  {nil, queue, 2, []string{"a", "b"}, []string{"c", "p", "q"}, nil},
		"the last copy stays":  {nil, queue, 3, []string{"a", "b", "p", "q"}, []string{"c"}, map[string]string{"c": "m"}},
		"one at a time":        {nil, queue, 1, []string{"a"}, []string{"b", "c", "p", "q"}, nil},
		"the helper is first":  {nil, []string{"q", "a", "p"}, 1, []string{"q", "p"}, []string{"a"}, nil},
		"others are away":      {func(c *Controller, run *rolloutRun) { away(c, run, "a", "b") }, []string{"c"}, 2, nil, []string{"c"}, map[string]string{"c": "m"}},
		"others were never on": {func(c *Controller, run *rolloutRun) { away(c, run, "a", "b"); clear(run.touched) }, []string{"c"}, 2, []string{"c"}, nil, nil},
		"another model was away": {func(c *Controller, run *rolloutRun) {
			away(c, run, "a")
			run.serves["a"] = "x"
			away(c, run, "b")
			run.serves["b"] = "x"
		}, []string{"c"}, 2, []string{"c"}, nil, nil},
		"only a single copy":               {nil, []string{"p", "q"}, 2, []string{"p", "q"}, nil, nil},
		"a pool taken apart by the switch": {func(c *Controller, _ *rolloutRun) { c.settings.PoolingEnabled = nil }, []string{"q", "p"}, 1, []string{"q"}, []string{"p"}, nil},
	} {
		c, run := midUpdate(t)
		if tc.change != nil {
			tc.change(c, run)
		}
		wave, rest, why := c.nextWaveLocked(run, tc.queue, tc.size)
		if !slices.Equal(wave, tc.wave) || !slices.Equal(rest, tc.rest) || len(why) != len(tc.why) || len(tc.why) > 0 && !reflect.DeepEqual(why, tc.why) {
			t.Errorf("%s: wave %v, rest %v, why %v; want %v, %v, %v", name, wave, rest, why, tc.wave, tc.rest, tc.why)
		}
	}
}

// When a pool counts as answering, as away, as up to date and as coming back.
func TestHowAPoolStandsDuringAnUpdate(t *testing.T) {
	type state struct{ settled, away, current, coming bool }
	version := func(c *Controller, id, v string) { c.nodes[id].Hello.AgentVersion = v }
	for name, tc := range map[string]struct {
		change func(c *Controller)
		want   state
	}{
		"before the update": {func(*Controller) {}, state{settled: true}},
		"both updated":      {func(c *Controller) { version(c, "p", "2.0.0"); version(c, "q", "2.0.1") }, state{settled: true, current: true}},
		"its main node":     {func(c *Controller) { version(c, "p", "2.0.0") }, state{settled: true}},
		"its helper":        {func(c *Controller) { version(c, "q", "2.0.0") }, state{settled: true}},
		"a helper in a container keeps its version": {func(c *Controller) { version(c, "p", "2.0.0"); c.nodes["q"].Hello.Container = true }, state{settled: true, current: true}},
		"a helper of a system without an update":    {func(c *Controller) { version(c, "p", "2.0.0"); c.nodes["q"].Hello.OS = "darwin" }, state{settled: true, current: true}},
		"a helper that never said hello":            {func(c *Controller) { version(c, "p", "2.0.0"); c.nodes["q"].Hello = nil }, state{settled: true}},
		"a helper is away":                          {func(c *Controller) { version(c, "p", "2.0.0"); version(c, "q", "2.0.0"); c.liveLocked("q").conn = nil }, state{away: true, coming: true}},
		"the main node is away":                     {func(c *Controller) { c.liveLocked("p").conn = nil }, state{away: true, coming: true}},
		"a helper is about to restart":              {func(c *Controller) { c.liveLocked("q").update = &UpdateStatus{State: "sent", Updated: time.Now()} }, state{coming: true}},
		"to be set up again":                        {func(c *Controller) { c.nodes["p"].PoolDue = true }, state{coming: true}},
		"the model is loading":                      {func(c *Controller) { c.liveLocked("p").hb.InferenceRdy = false }, state{coming: true}},
		"paused":                                    {func(c *Controller) { c.liveLocked("p").hb.Paused = true }, state{}},
		"a game has the card":                       {func(c *Controller) { h := c.liveLocked("p").hb; h.InferenceRdy, h.GPUYielding = false, true }, state{}},
		"unloaded by hand":                          {func(c *Controller) { c.liveLocked("p").hb.InferenceRdy = false; c.nodes["p"].LoadPrefs = nil }, state{}},
		"no pool any more":                          {func(c *Controller) { c.liveLocked("p").hb.InferenceRdy = false; c.nodes["p"].Pool = nil }, state{settled: true}},
		"pooling was switched off":                  {func(c *Controller) { c.liveLocked("p").hb.InferenceRdy = false; c.settings.PoolingEnabled = nil }, state{settled: true}},
	} {
		c, run := midUpdate(t)
		tc.change(c)
		if got := (state{c.poolSettledLocked("p"), c.poolAwayLocked("p"), c.poolCurrentLocked(run, "p"), c.poolComingBackLocked("p")}); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
	c, run := midUpdate(t)
	if !c.poolSettledLocked("gone") || c.poolCurrentLocked(run, "gone") || c.poolComingBackLocked("gone") {
		t.Error("a deleted node is waited for")
	}
	if got := c.poolMainsLocked(); !reflect.DeepEqual(got, map[string]string{"p": "p", "q": "p"}) {
		t.Errorf("pools %v", got)
	}
	c.settings.PoolingEnabled = nil
	if got := c.poolMainsLocked(); len(got) != 0 {
		t.Errorf("pools with pooling off: %v", got)
	}
}

// A pool that failed before the update says nothing about the new version until it answers again.
func TestAFailingPoolJudgesOnceItAnswers(t *testing.T) {
	c, run := midUpdate(t)
	run.failing["p"], run.pools = true, map[string]bool{}
	c.liveLocked("p").hb.InferenceRdy = false
	c.poolsThatWorkAgainLocked(run)
	if !run.failing["p"] || run.pools["p"] {
		t.Fatal("a pool that does not answer was taken back")
	}
	c.liveLocked("p").hb.InferenceRdy = true
	c.poolsThatWorkAgainLocked(run)
	if run.failing["p"] || !run.pools["p"] {
		t.Error("a pool that answers is not judged")
	}
}

// What a node's check says about the update: which failures count, which are left out, and which stop it.
func TestWhatAFailedCheckMeans(t *testing.T) {
	loading, away, gone := errStillLoading, errPoolAway, errors.New("it is offline")
	for name, tc := range map[string]struct {
		in     canaryInfo
		r      followed
		first  bool
		stops  bool
		passed int
		left   int
		gaveUp bool
		hold   string
	}{
		"passed":                          {in: canaryInfo{}, passed: 1},
		"checked a second time":           {in: canaryInfo{passed: true}, passed: 0},
		"a pool node stays offline":       {r: followed{failed: "check", err: away}, first: true, passed: 1},
		"a later node still loads":        {r: followed{failed: "check", err: loading}, passed: 1, gaveUp: true},
		"a first node still loads":        {r: followed{failed: "check", err: loading}, first: true, stops: true, hold: "2.0.0"},
		"the first try with a pool":       {in: canaryInfo{strict: true}, r: followed{failed: "check", err: loading}, stops: true, hold: "2.0.0"},
		"a later node refuses the update": {r: followed{failed: "back", err: gone}, left: 1},
		"a first node refuses the update": {r: followed{failed: "back", err: gone}, first: true, stops: true},
		"a later node does not come back": {r: followed{failed: "back", err: gone, tried: true}, stops: true, hold: "2.0.0"},
		"a later node fails a call":       {r: followed{failed: "check", err: gone}, stops: true, hold: "2.0.0"},
	} {
		c, run := midUpdate(t)
		c.rollout = &rolloutState{State: "rolling"}
		in := tc.in
		in.id, in.name, in.platform, in.version = "a", "node-a", "linux-amd64", "2.0.0"
		got := c.judge(run, []canaryInfo{in}, []followed{tc.r}, tc.first)
		if (got != "") != tc.stops || run.passed != tc.passed || len(run.left) != tc.left || run.gaveUp["a"] != tc.gaveUp {
			t.Errorf("%s: %q, passed %d, left %v, gave up %v", name, got, run.passed, run.left, run.gaveUp)
		}
		if c.settings.GitHubHoldVersion != tc.hold {
			t.Errorf("%s: on hold %q, want %q", name, c.settings.GitHubHoldVersion, tc.hold)
		}
	}
}

// The wait for a node's model ends early for reasons that say nothing about the build, and tells a failure from a slow load.
func TestHowTheWaitForAModelEnds(t *testing.T) {
	poll, wait, mate := rolloutPoll, rolloutModelWait, poolMateWait
	rolloutPoll, poolMateWait = time.Millisecond, time.Millisecond
	t.Cleanup(func() { rolloutPoll, rolloutModelWait, poolMateWait = poll, wait, mate })
	for name, tc := range map[string]struct {
		id     string
		long   bool // it may take long: only what ends the wait early does
		change func(c *Controller)
		ok     func(err error) bool
	}{
		"paused meanwhile":    {"a", true, func(c *Controller) { h := c.liveLocked("a").hb; h.Paused, h.InferenceRdy = true, false }, func(err error) bool { return err == nil }},
		"a game has the card": {"a", true, func(c *Controller) { h := c.liveLocked("a").hb; h.GPUYielding, h.InferenceRdy = true, false }, func(err error) bool { return err == nil }},
		"a helper stays away": {"p", true, func(c *Controller) { c.liveLocked("q").conn = nil }, func(err error) bool { return errors.Is(err, errPoolAway) }},
		"still loading":       {"a", false, func(c *Controller) { c.liveLocked("a").hb.InferenceRdy = false }, func(err error) bool { return errors.Is(err, errStillLoading) }},
		"an old report":       {"a", false, func(c *Controller) { c.liveLocked("a").hb.recv = time.Now().Add(-time.Hour) }, func(err error) bool { return errors.Is(err, errStillLoading) }},
		"no report":           {"a", false, func(c *Controller) { c.liveLocked("a").hb = nil }, func(err error) bool { return errors.Is(err, errStillLoading) }},
		"the load failed": {"a", false, func(c *Controller) {
			h := c.liveLocked("a").hb
			h.InferenceRdy, h.LoadedModel, h.LlamaError = false, "", "no"
		}, func(err error) bool { return err != nil && !errors.Is(err, errStillLoading) }},
		"the load of a pool fails": {"p", false, func(c *Controller) {
			h := c.liveLocked("p").hb
			h.InferenceRdy, h.LoadedModel, h.LlamaError = false, "", "no"
		}, func(err error) bool { return errors.Is(err, errStillLoading) }},
	} {
		c, _ := midUpdate(t)
		tc.change(c)
		if rolloutModelWait = 20 * time.Millisecond; tc.long {
			rolloutModelWait = time.Hour
		}
		if err := c.checkCanaryModel(tc.id, time.Now().Add(-time.Minute)); !tc.ok(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSmallRolloutRules(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{context.DeadlineExceeded, true},
		{fmt.Errorf("call: %w", context.DeadlineExceeded), true},
		{errf("timeout", true, "late"), true},
		{errf("busy", true, "later"), false},
		{errors.New("job timed_out"), true},
		{errors.New("it timed out"), true},
		{errors.New("no such model"), false},
	} {
		if timedOut(tc.err) != tc.want {
			t.Errorf("%v: %v", tc.err, !tc.want)
		}
	}
	c, run := midUpdate(t)
	job := func(node, what, status string) *JobRec { return &JobRec{NodeID: node, Command: what, Status: status} }
	for _, tc := range []struct {
		job  *JobRec
		want bool
	}{{job("a", "Chat", "running"), true}, {job("a", "Chat", "succeeded"), false}, {job("b", "Chat", "running"), false}, {job("a", updateCheckLabel, "running"), false}} {
		c.jobs = map[string]*JobRec{"j": tc.job}
		if c.busyWithOthers("a") != tc.want {
			t.Errorf("%+v: %v", tc.job, !tc.want)
		}
	}
	if err := errf("busy", true, "later"); !c.refusesWork("a", err) || !c.refusesWork("gone", err) || c.refusesWork("a", errors.New("no")) {
		t.Error("which errors say that a node takes no work")
	}
	c.liveLocked("a").hb.Paused, c.liveLocked("b").hb.GPUYielding = true, true
	if !c.refusesWork("a", errors.New("no")) || c.isYielding("a") || !c.isYielding("b") || c.isYielding("gone") {
		t.Error("a paused node, or one that yields its card")
	}
	// Going back from a version stops a rollout to it and to older ones, not one to a newer build.
	c.rollout = &rolloutState{}
	for back, want := range map[string]bool{"": false, "2.0.0": true, "2.0.1": true, "1.9.9": false} {
		c.rollout.wentBack = back
		if v, held := c.putOnHold(run); held != want || held && v != "2.0.0" {
			t.Errorf("went back from %q: %q %v", back, v, held)
		}
	}
	if run.systemOf("c") != "linux-amd64" || run.systemOf("gone") != "" {
		t.Error("the system of a node")
	}
	infos := func(names string) (out []canaryInfo) {
		for n := range strings.FieldsSeq(names) {
			out = append(out, canaryInfo{name: n})
		}
		return out
	}
	if got := someNames(infos("d b a c")); got != "a, b, c, d" {
		t.Errorf("four: %s", got)
	}
	if got := someNames(infos("d b e a c")); got != "a, b, c and 2 more" {
		t.Errorf("five: %s", got)
	}
	for n := 1; n <= 12; n++ {
		run.left = append(run.left, fmt.Sprint(n))
		want := strings.Join(run.left[:min(n, 10)], "; ")
		if n > 10 {
			want += fmt.Sprintf("; and %d more", n-10)
		}
		if got := run.leftText(); got != want {
			t.Errorf("%d left: %q", n, got)
		}
	}
}

// How long a model may take after an update grows with the file of the model the node runs or is set to load.
func TestWaitForABigModelIsLonger(t *testing.T) {
	c, run := midUpdate(t)
	c.models["huge"] = &ModelRec{Name: "huge", Status: "ready", Files: []ModelFile{{Path: "huge.gguf", Bytes: 90 << 30}}}
	small := c.reloadWait("a")
	if small != rolloutModelWait || c.reloadWait("gone") != rolloutModelWait {
		t.Fatalf("a small model waits %s", small)
	}
	c.liveLocked("a").hb.LoadedModel = "huge"
	loaded := c.reloadWait("a")
	c.liveLocked("a").hb.LoadedModel = ""
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "huge"}
	if set := c.reloadWait("a"); loaded <= small || set != loaded {
		t.Fatalf("huge: loaded %s, set to load %s, small %s", loaded, set, small)
	}
	c.liveLocked("a").hb.LoadedModel = "huge" // named twice, counted once
	if got := c.reloadWait("a"); got != loaded {
		t.Errorf("counted twice: %s, want %s", got, loaded)
	}
	// The rollout waits as long as the slowest model that is away because of it.
	run.touched["a"] = true
	if got := c.copiesBackWait(run); got != rolloutModelWait {
		t.Errorf("the model is there, and the wait is %s", got)
	}
	c.liveLocked("a").conn = nil
	if got := c.copiesBackWait(run); got != loaded {
		t.Errorf("wait %s, want %s", got, loaded)
	}
	run.serves["a"] = ""
	if got := c.copiesBackWait(run); got != rolloutModelWait {
		t.Errorf("it served nothing, and the wait is %s", got)
	}
}
