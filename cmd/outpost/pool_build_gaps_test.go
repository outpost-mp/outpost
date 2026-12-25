package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Which build a pool loads on when b300 is out: what it passed on before, what other pools know, what failed.
func TestWhichBuildAPoolLoadsOn(t *testing.T) {
	members := []string{"a", "b"}
	type rig struct {
		c     *Controller
		build string
	}
	fail := func(r *rig) { r.c.setPoolFailed("b300", "it hung") }
	run := func(c *Controller, id, build string) { c.nodes[id].Hello.Runtime.Build = build }
	for name, tc := range map[string]struct {
		change func(r *rig)
		want   string
		good   string // to go back to
		tries  bool   // it is noted as the first to try the build
		kept   bool
		known  string // PoolBuild of the main node afterwards
	}{
		"the first pool to try it":                          {func(*rig) {}, "b300", "b200", true, false, "b200"},
		"no build at all":                                   {func(r *rig) { r.build = "" }, "", "", false, false, ""},
		"the owner chose the build":                         {func(r *rig) { r.c.settings.LlamaBuild = "b300"; fail(r) }, "b300", "", false, false, ""},
		"it failed in a pool":                               {fail, "b200", "b300", false, true, "b200"},
		"another pool passed on it":                         {func(r *rig) { r.c.nodes["d"].PoolBuild = "b300" }, "b300", "b200", false, false, "b200"},
		"it passed on it itself":                            {func(r *rig) { r.c.nodes["a"].PoolBuild = "b300" }, "b300", "", false, false, "b300"},
		"another pool tries it":                             {func(r *rig) { r.c.poolTry = poolTry{"d", "b300"} }, "b200", "", false, false, "b200"},
		"it tries it itself already":                        {func(r *rig) { r.c.poolTry = poolTry{"a", "b300"} }, "b300", "b200", true, false, "b200"},
		"another pool tries another build":                  {func(r *rig) { r.c.poolTry = poolTry{"d", "b400"} }, "b300", "b200", false, false, "b200"},
		"its nodes run it and it never passed":              {func(r *rig) { run(r.c, "a", "b300"); run(r.c, "b", "b300") }, "b300", "", false, false, ""},
		"its nodes run it and it failed":                    {func(r *rig) { run(r.c, "a", "b300"); run(r.c, "b", "b300"); r.c.nodes["d"].PoolBuild = "b200"; fail(r) }, "b200", "b300", false, true, ""},
		"its nodes run it, it failed, nobody knows another": {func(r *rig) { run(r.c, "a", "b300"); run(r.c, "b", "b300"); fail(r) }, "b300", "", false, false, ""},
		"its nodes run two builds":                          {func(r *rig) { run(r.c, "b", "b100") }, "b300", "", false, false, ""},
		"two builds, and it knows one":                      {func(r *rig) { run(r.c, "b", "b100"); r.c.nodes["a"].PoolBuild = "b200" }, "b300", "b200", true, false, "b200"},
		"it knows one that is not to be had":                {func(r *rig) { run(r.c, "b", "b100"); r.c.nodes["a"].PoolBuild = "b150"; fail(r) }, "b300", "", false, false, "b150"},
		"a deleted node in the list":                        {func(r *rig) { r.c.nodes["x"] = nil }, "b300", "b200", true, false, "b200"},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _, _ := poolBuildFixture(t)
			r := &rig{c, "b300"}
			c.mu.Lock()
			for _, id := range []string{"a", "b"} {
				if h := c.nodes[id].Hello; h.Runtime == nil || h.Runtime.Build != "b200" {
					t.Fatalf("the rig's node %s runs %+v", id, h.Runtime)
				}
				hello, rt := *c.nodes[id].Hello, *c.nodes[id].Hello.Runtime
				hello.Runtime = &rt
				c.nodes[id].Hello = &hello
			}
			c.mu.Unlock()
			tc.change(r)
			pr := &poolRun{}
			if got := c.poolBuildNow(t.Context(), "a", members, r.build, pr); got != tc.want {
				t.Fatalf("it loads on %q, want %q", got, tc.want)
			}
			if pr.good != tc.good || pr.kept != tc.kept || (pr.done != nil) != tc.tries || c.nodes["a"].PoolBuild != tc.known {
				t.Errorf("goes back to %q (kept %v), tries %v, knows %q; want %q (%v), %v, %q", pr.good, pr.kept, pr.done != nil, c.nodes["a"].PoolBuild, tc.good, tc.kept, tc.tries, tc.known)
			}
			if tc.tries {
				if c.poolTry != (poolTry{"a", "b300"}) {
					t.Errorf("the try is noted as %+v", c.poolTry)
				}
				c.poolTry = poolTry{"d", "b400"}
				pr.done()
				if c.poolTry.main != "d" {
					t.Error("the end of this try ended that of another pool")
				}
				c.poolTry = poolTry{"a", "b300"}
				if pr.done(); c.poolTry != (poolTry{}) {
					t.Error("the try is still noted after its end")
				}
			}
		})
	}
}

// A build that failed in a pool is left alone for a week; a time from the future (a clock that was wrong) does not make that longer.
func TestHowLongAFailedPoolBuildIsLeftAlone(t *testing.T) {
	c, _, _, _ := poolBuildFixture(t)
	for age, want := range map[time.Duration]string{time.Minute: "bad", poolFailedFor - time.Hour: "bad", poolFailedFor + time.Hour: "", -clockFuture / 2: "bad", -clockFuture - time.Hour: ""} {
		c.rtCache.st.PoolFailed = map[string]poolFail{"b300": {"bad", time.Now().Add(-age)}}
		if got := c.poolFailed("b300"); got != want {
			t.Errorf("after %s: %q, want %q", age, got, want)
		}
	}
	if c.poolFailed("b299") != "" {
		t.Error("another build failed as well")
	}
	c.rtCache.st.PoolFailed = nil
	for i := range 20 {
		c.setPoolFailed(fmt.Sprint("b", i), "bad")
	}
	if len(c.rtCache.st.PoolFailed) != 20 || c.poolFailed("b0") == "" {
		t.Errorf("%d builds kept, want 20", len(c.rtCache.st.PoolFailed))
	}
	if c.setPoolFailed("b20", "bad"); len(c.rtCache.st.PoolFailed) != 1 || c.poolFailed("b20") == "" {
		t.Errorf("%d builds kept after the list was full", len(c.rtCache.st.PoolFailed))
	}
	c.notePoolBuild("a", "b300")
	c.notePoolBuild("a", "")
	c.notePoolBuild("gone", "b300")
	if c.nodes["a"].PoolBuild != "b300" {
		t.Errorf("it passed on %q", c.nodes["a"].PoolBuild)
	}
}

// When a failed load may be the fault of the build, and when it certainly is.
func TestWhenABuildIsBlamed(t *testing.T) {
	for _, tc := range []struct {
		stage, err string
		may, sure  bool
	}{
		{"load", serverStoppedLoading, true, true},
		{"load", poolTestFailed, true, true},
		{"load", "node-b, " + helperLost, true, false},
		{"load", "node-b " + helperAbsent, true, false},
		{"load", "node-b " + helperAbsent + ": failed to allocate buffer", true, false},
		{"load", "node-b, " + helperLost + ": out of memory", false, false},
		{"load", poolTestFailed + ": out of memory", false, false},
		{"load", "the file is damaged", false, false},
		{"helpers", serverStoppedLoading, false, false},
		{"files", poolTestFailed, false, false},
		{"", serverStoppedLoading, false, false},
	} {
		if may, sure := poolBuildFault(tc.stage, errors.New(tc.err)); may != tc.may || sure != tc.sure {
			t.Errorf("%s: %s: %v, %v", tc.stage, tc.err, may, sure)
		}
	}
}

// A pool does not go back to its older build when that cannot help, or when it did so a short time ago.
func TestWhenAPoolDoesNotGoBack(t *testing.T) {
	first := errors.New(serverStoppedLoading)
	for name, tc := range map[string]struct {
		change func(c *Controller, pr *poolRun)
		err    error
		back   bool
	}{
		"it goes back": {func(*Controller, *poolRun) {}, first, true},
		"an hour after the last time": {func(c *Controller, _ *poolRun) {
			c.liveLocked("a").poolBack = time.Now().Add(-poolBackEvery - time.Minute)
		}, first, true},
		"soon after the last time": {func(c *Controller, _ *poolRun) {
			c.liveLocked("a").poolBack = time.Now().Add(-poolBackEvery + time.Minute)
		}, first, false},
		"the install failed":        {func(_ *Controller, pr *poolRun) { pr.stage = "install" }, errors.New("no file"), true},
		"a helper did not start":    {func(_ *Controller, pr *poolRun) { pr.stage = "helpers" }, errors.New("no port"), true},
		"the files did not arrive":  {func(_ *Controller, pr *poolRun) { pr.stage = "files" }, errors.New("no file"), false},
		"no older build is known":   {func(_ *Controller, pr *poolRun) { pr.good = "" }, first, false},
		"it was on the older build": {func(_ *Controller, pr *poolRun) { pr.good = pr.build }, first, false},
		"it never got to a build":   {func(_ *Controller, pr *poolRun) { pr.build = "" }, first, false},
		"a node went away":          {func(*Controller, *poolRun) {}, fmt.Errorf("%w: %s", errNodeAway, serverStoppedLoading), false},
		"a helper is offline":       {func(c *Controller, _ *poolRun) { c.liveLocked("b").conn = nil }, first, false},
		"a helper came back":        {func(c *Controller, _ *poolRun) { c.liveLocked("a").poolStale = time.Now() }, first, false},
		"no pool any more":          {func(c *Controller, _ *poolRun) { c.nodes["a"].Pool = nil }, first, false},
		"the node was deleted":      {func(c *Controller, _ *poolRun) { delete(c.nodes, "a") }, first, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, a, _, _ := poolBuildFixture(t)
			a.loadsOnlyOn(poolBad, "b200")
			pr := &poolRun{build: "b300", good: "b200", stage: "load"}
			c.nodes["a"].Hello.Runtime.Build = "b300"
			c.nodes["b"].Hello.Runtime.Build = "b300"
			c.mu.Lock()
			tc.change(c, pr)
			c.mu.Unlock()
			if err := c.poolGoesBack(t.Context(), "a", ModelLoad{Name: "m"}, pr, tc.err); (err == nil) != tc.back {
				t.Errorf("went back: %v (%v)", err == nil, err)
			}
			if !tc.back && len(a.told()) != 0 {
				t.Errorf("the node was sent %v", a.told())
			}
		})
	}
	c, a, _, _ := poolBuildFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.poolGoesBack(ctx, "a", ModelLoad{Name: "m"}, &poolRun{build: "b300", good: "b200", stage: "load"}, first); err == nil || len(a.told()) != 0 {
		t.Errorf("a load that was cancelled went on: %v, %v", err, a.told())
	}
}
