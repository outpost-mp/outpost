package main

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// closedNow are working hours that are not now: a minute of a day three days from now.
func closedNow() *WorkHours {
	return &WorkHours{Days: []int{(int(time.Now().Weekday()) + 3) % 7}, From: "00:00", To: "00:01"}
}

// Which busy models are worth a second copy, for a request that names its model and for one that takes any.
func TestWhichBusyModelsAreCopied(t *testing.T) {
	const other = "qwen2.5-coder-7b-q4km"
	busyToo := func(c *Controller) { // n2 answers something with the smaller model
		libModel(c, other, false)
		c.liveLocked("n2").hb = &Heartbeat{LoadedModel: other, InferenceRdy: true}
		c.liveLocked("n2").reserved = 1
	}
	for name, tc := range map[string]struct {
		change func(c *Controller)
		model  string
		want   []string
	}{
		"any model: the strongest first": {busyToo, "", []string{other, byNameModel}},
		"by name":                        {busyToo, other, []string{other}},
		"any model, something is being loaded": {func(c *Controller) {
			busyToo(c)
			c.apiLoads = map[string]*apiLoad{"something": {}}
		}, "", nil},
		"any model, a node is being set up": {func(c *Controller) {
			busyToo(c)
			setPlacing(c, map[string]*placing{"x": {model: "something", done: make(chan struct{})}})
		}, "", nil},
		"by name, something else is being loaded": {func(c *Controller) {
			busyToo(c)
			c.apiLoads = map[string]*apiLoad{"something": {}}
		}, other, []string{other}},
		"a model on a paused node":            {func(c *Controller) { busyToo(c); c.peekLiveLocked("n2").hb.Paused = true }, "", []string{byNameModel}},
		"a model that does not answer yet":    {func(c *Controller) { busyToo(c); c.peekLiveLocked("n2").hb.InferenceRdy = false }, "", []string{byNameModel}},
		"a model outside its node's hours":    {func(c *Controller) { busyToo(c); c.nodes["n2"].Hours = closedNow() }, "", []string{byNameModel}},
		"a model on a node that is away":      {func(c *Controller) { busyToo(c); c.peekLiveLocked("n2").conn = nil }, "", []string{byNameModel}},
		"a node that has said nothing yet":    {func(c *Controller) { c.peekLiveLocked("n2").hb = nil }, "", []string{byNameModel}},
		"a node that is loading a model":      {func(c *Controller) { busyToo(c); c.pipelines = map[string]*pipeline{"n2": {}} }, "", nil},
		"a node that will be back in a jiffy": {func(c *Controller) { busyToo(c); c.liveLocked("n2").restarts = time.Now() }, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := copyRig(t)
			c.mu.Lock()
			defer c.mu.Unlock()
			tc.change(c)
			if got := c.busyModelsLocked(tc.model, time.Now()); !slices.Equal(got, tc.want) {
				t.Errorf("%v, want %v", got, tc.want)
			}
		})
	}
}

// A copy gets the longest context the model runs with now, and only what a node really has loaded counts.
func TestACopyGetsTheSameContext(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(c *Controller)
		want   int
	}{
		"as loaded":                      {func(c *Controller) {}, 32768},
		"the settings of another model":  {func(c *Controller) { c.nodes["n"].LoadPrefs.Name = "other" }, 8192},
		"a node with something else now": {func(c *Controller) { c.peekLiveLocked("n").hb.LoadedModel = "other" }, 8192},
		"a node that is away":            {func(c *Controller) { c.peekLiveLocked("n").conn = nil }, 8192},
		"a node without settings":        {func(c *Controller) { c.nodes["n"].LoadPrefs = nil }, 8192},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := copyRig(t)
			c.mu.Lock()
			defer c.mu.Unlock()
			c.models[byNameModel].Ctx = 8192
			tc.change(c)
			p := c.planCopyLocked(byNameModel, false)
			if p == nil || p.Node != "n2" || p.Ctx != tc.want {
				t.Errorf("%+v, want a copy on n2 with a context of %d", p, tc.want)
			}
		})
	}
}

// A node is left alone while anything at all uses it.
func TestNodesACopyMayNotTake(t *testing.T) {
	for name, change := range map[string]func(c *Controller){
		"it answers something":          func(c *Controller) { c.peekLiveLocked("n2").hb.InferenceBusy = 1 },
		"a game has its graphics card":  func(c *Controller) { c.peekLiveLocked("n2").hb.GPUYielding = true },
		"it is being benchmarked":       func(c *Controller) { c.nodes["n2"].Benching = true },
		"a load is under way":           func(c *Controller) { c.pipelines = map[string]*pipeline{"n2": {}} },
		"outside its hours":             func(c *Controller) { c.nodes["n2"].Hours = closedNow() },
		"it cools down after a failure": func(c *Controller) { c.liveLocked("n2").cooldown = time.Now().Add(time.Minute) },
		"it restarts":                   func(c *Controller) { c.liveLocked("n2").restarts = time.Now() },
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := copyRig(t)
			c.mu.Lock()
			defer c.mu.Unlock()
			if p := c.planCopyLocked(byNameModel, false); p == nil || p.Node != "n2" {
				t.Fatalf("the plain rig: %+v, want a copy on n2", p)
			}
			change(c)
			if p := c.planCopyLocked(byNameModel, false); p != nil {
				t.Errorf("a copy would go to %s", p.Node)
			}
		})
	}
}

// An app that asks for a model no node can load now is told when asking again may help: soon when a node only has
// to finish something, later when it is paused.
func TestWhenToAskForAModelAgain(t *testing.T) {
	cooling := chatSwitchCool - 9*time.Minute
	paused := func(c *Controller) { c.peekLiveLocked("n").hb.Paused = true }
	for name, tc := range map[string]struct {
		change   func(c *Controller)
		code     int
		min, max time.Duration
	}{
		"paused":             {paused, 503, retryMost, retryMost},
		"a game is played":   {func(c *Controller) { c.peekLiveLocked("n").hb.GPUYielding = true }, 503, retryMost, retryMost},
		"outside its hours":  {func(c *Controller) { c.nodes["n"].Hours = closedNow() }, 503, retryMost, retryMost},
		"busy":               {func(c *Controller) { c.liveLocked("n").reserved = 1 }, 503, retryBusy, retryBusy},
		"loading":            {func(c *Controller) { c.pipelines = map[string]*pipeline{"n": {}} }, 503, retryBusy, retryBusy},
		"one paused, 1 busy": {func(c *Controller) { paused(c); addNode(c, "n2", ""); c.liveLocked("n2").reserved = 1 }, 503, retryBusy, retryBusy},
		"changed 9 minutes ago": {func(c *Controller) {
			c.peekLiveLocked("n").hb.LoadedModel = "other"
			c.chatSw.noteSwitch("n")
			c.chatSw.switched["n"] = time.Now().Add(-9 * time.Minute)
		}, 503, cooling - 30*time.Second, cooling},
		"still being added":  {func(c *Controller) { c.models[byNameModel].Status = "downloading" }, 503, retryMost, retryMost},
		"not in the library": {func(c *Controller) { delete(c.models, byNameModel) }, 404, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			for range 8 { // the nodes are looked at in any order
				c, _, _ := byNameMux(t)
				c.mu.Lock()
				c.liveLocked("n").hb = &Heartbeat{}
				tc.change(c)
				p, err := c.planNamedModelLocked(byNameModel, false)
				c.mu.Unlock()
				var le *loadErr
				if p != nil || !errors.As(err, &le) || le.code != tc.code || le.again < tc.min || le.again > tc.max {
					t.Fatalf("%+v, %+v; want code %d and a time between %v and %v", p, err, tc.code, tc.min, tc.max)
				}
			}
		})
	}
}
