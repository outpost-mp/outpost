package main

import (
	"context"
	"strings"
	"testing"
)

// A pool loads on a build that is new enough for its model, newer than the one it would otherwise take.
func TestPoolBuildForAModelThatNeedsNewer(t *testing.T) {
	compatGitHub(t, []string{"b700", "b650"}, []string{"v1.2.0"}, []string{"v1.2.0"})
	ctx := context.Background()
	c := compatCluster(t, map[string]string{"pc": "b600"})
	for _, tc := range []struct {
		name      string
		need      llamaNeed
		want, err string
	}{
		{"nothing special", llamaNeed{}, "b650", ""},
		{"it is new enough", llamaNeed{load: 650}, "b650", ""},
		{"a newer one to load", llamaNeed{load: 690}, "b700", ""},
		{"a newer one for pictures", llamaNeed{load: 600, pictures: 690}, "b700", ""},
		{"none for pictures: loads without", llamaNeed{load: 600, pictures: 900}, "b650", ""},
		{"a newer one loads, none shows pictures", llamaNeed{load: 690, pictures: 900}, "b700", ""},
		{"none at all", llamaNeed{load: 900}, "", "needs llama.cpp b900 or newer"},
	} {
		got, err := c.poolBuildFor(ctx, []string{"pc"}, "m", "b650", tc.need)
		if got != tc.want || tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "pc")) {
			t.Errorf("%s: %q %v, want %q %q", tc.name, got, err, tc.want, tc.err)
		}
	}
	c.settings.LlamaBuild = "b650"
	if got, err := c.poolBuildFor(ctx, []string{"pc"}, "m", "b650", llamaNeed{load: 690}); err == nil || !strings.Contains(err.Error(), "Settings") {
		t.Errorf("a build held in Settings: %q %v", got, err)
	}
}

// Every node of a pool is asked whether it can get a new enough llama.cpp, not only the main one.
func TestBuildRefusalNamesTheHelper(t *testing.T) {
	compatGitHub(t, []string{"b14000"}, []string{"v1.2.0"}, []string{"v1.2.0"})
	ctx := context.Background()
	c := compatCluster(t, map[string]string{"pc": "b600", "jetson": "v1.2.0"})
	c.models = map[string]*ModelRec{"m": {Name: "m", Shape: &ModelShape{Arch: "nemochonk"}}}
	if err := c.buildRefusal(ctx, "pc", "m"); err != nil {
		t.Errorf("alone: %v", err)
	}
	err := c.buildRefusal(ctx, "pc", "m", "jetson")
	if err == nil || !strings.Contains(err.Error(), "b13445") || !strings.Contains(err.Error(), "jetson, one of the machines in this pool, can get only v1.2.0") {
		t.Errorf("with a helper on a compatible build: %v", err)
	}
}

// The older build a pool knows is not used for a model that cannot load on it.
func TestPoolDoesNotStayOnABuildTooOldForTheModel(t *testing.T) {
	for name, tc := range map[string]struct {
		need       llamaNeed
		failed     bool
		want, good string
	}{
		"cannot load on it":                 {llamaNeed{load: 300}, false, "b300", ""},
		"cannot load on it, newer failed":   {llamaNeed{load: 300}, true, "b300", ""},
		"only pictures need the newer":      {llamaNeed{load: 100, pictures: 300}, false, "b300", "b200"},
		"pictures, but newer failed before": {llamaNeed{load: 100, pictures: 300}, true, "b200", "b300"},
	} {
		c, _, _, _ := poolBuildFixture(t)
		c.nodes["a"].PoolBuild = "b200"
		if tc.failed {
			c.setPoolFailed("b300", "it hung")
		}
		pr := &poolRun{need: tc.need}
		if got := c.poolBuildNow(t.Context(), "a", []string{"a", "b"}, "b300", pr); got != tc.want || pr.good != tc.good {
			t.Errorf("%s: %q, goes back to %q; want %q, %q", name, got, pr.good, tc.want, tc.good)
		}
	}
}

// The whole load: a pool that needs a build newer than any there is stops before anything is sent, and one whose model
// needs the newer build gets it on every node.
func TestPooledLoadAndTheBuildItNeeds(t *testing.T) {
	c, a, b, _ := poolBuildFixture(t)
	c.models["m"].Shape = &ModelShape{Arch: "nemochonk"}
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !strings.Contains(err.Error(), "b13445") {
		t.Fatalf("no such build: %v", err)
	}
	wantTold(t, "main", a)
	wantTold(t, "helper", b)

	c, a, b, _ = poolBuildFixture(t)
	archBuilds["test-new"] = 300
	t.Cleanup(func() { delete(archBuilds, "test-new") })
	c.models["m"].Shape = &ModelShape{Arch: "test-new"}
	c.rtCache.st.Build = "b200" // the settled build of the pool is older than the model
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "main", a, "runtime.install b300", "model.load m")
	wantTold(t, "helper", b, "runtime.install b300", "rpc.start")
}

// A pool that has a new enough build stays on it, although newer releases are out.
func TestPoolStaysOnABuildThatIsNewEnough(t *testing.T) {
	compatGitHub(t, []string{"b700", "b650"}, nil, nil)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		run, passed, want string
		need              llamaNeed
	}{
		"its nodes run one":       {"b650", "", "b650", llamaNeed{load: 640}},
		"the pool passed on one":  {"b600", "b650", "b650", llamaNeed{load: 640}},
		"only pictures need more": {"b650", "b650", "b650", llamaNeed{load: 100, pictures: 640}},
		"what it has is too old":  {"b600", "b600", "b700", llamaNeed{load: 640}},
	} {
		c := compatCluster(t, map[string]string{"pc": tc.run})
		c.nodes["pc"].PoolBuild = tc.passed
		if got, err := c.poolBuildFor(ctx, []string{"pc"}, "m", "b600", tc.need); got != tc.want || err != nil {
			t.Errorf("%s: %q %v, want %q", name, got, err, tc.want)
		}
	}
}

// A release that failed in a pool is passed over for an older one that is new enough, and taken only when there is none.
func TestPoolPassesOverAReleaseThatFailedInAPool(t *testing.T) {
	compatGitHub(t, []string{"b700", "b650"}, nil, nil)
	ctx := context.Background()
	c := compatCluster(t, map[string]string{"pc": "b600"})
	c.setPoolFailed("b700", "it hung")
	for need, want := range map[int]string{640: "b650", 690: "b700"} {
		if got, err := c.poolBuildFor(ctx, []string{"pc"}, "m", "b600", llamaNeed{load: need}); got != want || err != nil {
			t.Errorf("a model that needs b%d: %q %v, want %q", need, got, err, want)
		}
	}
}
