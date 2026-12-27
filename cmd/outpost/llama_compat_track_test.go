package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	jetsonVariant = "linux-arm64-cpu-compat"
	oldMacVariant = "macos-x64-compat"
)

// compatGitHub answers like GitHub does: llama.cpp's own releases are numbered b600 and have files, its version
// tags have none, and Outpost's repository has the compatible builds of the version tags in between its own
// releases. listed are the compatible builds the release list still reaches, all those that exist by name.
func compatGitHub(t *testing.T, upstream, listed, all []string) {
	t.Helper()
	var srv *httptest.Server
	release := func(tag, llama string, suffixes ...string) map[string]any {
		as := []map[string]any{}
		for _, s := range suffixes {
			as = append(as, map[string]any{"name": "llama-" + llama + s, "size": 1, "browser_download_url": srv.URL + "/none/" + tag})
		}
		return map[string]any{"tag_name": tag, "assets": as}
	}
	main := func(tag string) map[string]any {
		return release(tag, tag, "-bin-ubuntu-x64.tar.gz", "-bin-macos-arm64.tar.gz")
	}
	compat := func(tag string) map[string]any {
		return release(compatTagPrefix+tag, tag, "-bin-ubuntu22-arm64.tar.gz", "-bin-macos-x64-noavx2.tar.gz")
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ours := strings.Contains(r.URL.Path, "/"+ghDefaultRepo+"/")
		if strings.HasSuffix(r.URL.Path, "/releases") {
			out := []map[string]any{}
			switch {
			case !ours:
				for _, tag := range upstream {
					out = append(out, main(tag))
				}
			case r.URL.Query().Get("page") == "1": // a full page of Outpost's own releases comes first
				for range 100 {
					out = append(out, release("v9.9.9", "none"))
				}
			case r.URL.Query().Get("page") == "2":
				for _, tag := range listed {
					out = append(out, compat(tag))
				}
			}
			json.NewEncoder(w).Encode(out)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/none/") {
			http.NotFound(w, r)
			return
		}
		want := path.Base(r.URL.Path)
		for _, tag := range all {
			if ours && want == compatTagPrefix+tag {
				json.NewEncoder(w).Encode(compat(tag))
				return
			}
		}
		if !ours && strings.HasPrefix(want, "b") {
			json.NewEncoder(w).Encode(main(want))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
}

// compatCluster has a plain Linux node ("pc"), two older arm64 nodes and an Intel Mac without AVX2.
func compatCluster(t *testing.T, builds map[string]string) *Controller {
	t.Helper()
	hellos := map[string]*Hello{
		"pc":      {OS: "linux", Arch: "amd64", Glibc: "2.39"},
		"jetson":  {OS: "linux", Arch: "arm64", Glibc: "2.35"},
		"jetson2": {OS: "linux", Arch: "arm64", Glibc: "2.35"},
		"mac":     {OS: "darwin", Arch: "amd64", NoAVX2: true},
	}
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, runtimes: map[string]*RuntimeRec{},
		rtCache: &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}}
	for id, h := range hellos {
		if b := builds[id]; b != "" {
			v, _ := nodeVariant(h)
			h.Runtime = &RuntimeInfo{Build: b, Variant: v}
		}
		c.nodes[id] = &NodeRec{ID: id, Name: id, Hello: h}
	}
	return c
}

// PL-2: a node on a compatible build was held to the other nodes' tag, which has no compatible build.
func TestCompatNodesHaveTheirOwnSettledBuild(t *testing.T) {
	compatGitHub(t, []string{"b700", "b690"}, []string{"v1.2.0"}, []string{"v1.2.0", "v1.1.0"})
	ctx := context.Background()
	c := compatCluster(t, map[string]string{"pc": "b600", "jetson": "v1.1.0"})
	target := func(id, variant, cur string) string { return c.settledTarget(ctx, id, variant, cur) }

	if got := target("jetson", jetsonVariant, "v1.1.0"); got != "v1.1.0" {
		t.Errorf("the arm64 node: %q, want the compatible build it runs", got)
	}
	if got := target("pc", "linux-x64-cpu", "b600"); got != "b600" {
		t.Errorf("the plain node: %q, want b600 (a version tag must not become the shared build)", got)
	}
	if got := target("mac", oldMacVariant, ""); got != "v1.2.0" {
		t.Errorf("a Mac with nothing installed: %q, want the newest compatible build", got)
	}

	// A week on, each group tries its own newest build, and one trial does not touch the other.
	st := &c.rtCache.st
	old := time.Now().Add(-8 * 24 * time.Hour)
	st.Since, st.track(jetsonVariant).Since = old, old
	if got := target("jetson", jetsonVariant, "v1.1.0"); got != "v1.2.0" {
		t.Errorf("the arm64 trial: %q", got)
	}
	if got := target("jetson2", jetsonVariant, ""); got != "v1.1.0" {
		t.Errorf("the second arm64 node during the trial: %q", got)
	}
	if got := target("pc", "linux-x64-cpu", "b600"); got != "b700" || st.TrialNode != "pc" {
		t.Errorf("the plain trial: %q on %s", got, st.TrialNode)
	}

	// A compatible build that failed is not tried again, also after a restart, and the shared trial goes on.
	c.settledFailNode("jetson", jetsonVariant, "v1.2.0", "it did not load a model")
	c.rtCache.st, c.rtCache.stLoaded = settledState{}, false
	if got := target("jetson", jetsonVariant, "v1.1.0"); got != "v1.1.0" {
		t.Errorf("after the failed trial: %q", got)
	}
	if got := c.settledTrialOf("pc", "linux-x64-cpu"); got != "b700" {
		t.Errorf("the shared trial after a compatible one failed: %q", got)
	}
	// A node ahead of its group is not moved back.
	if got := target("jetson2", jetsonVariant, "v1.10.0"); got != "v1.10.0" {
		t.Errorf("a node ahead: %q", got)
	}
}

// An older Outpost let a compatible node set the shared build, which left every other node without a file.
func TestSharedBuildRepairedFromVersionTag(t *testing.T) {
	compatGitHub(t, []string{"b700"}, []string{"v1.2.0"}, []string{"v1.2.0"})
	ctx := context.Background()
	for name, was := range map[string]settledState{
		"settled":  {Build: "v1.2.0", Since: time.Now()},
		"scrolled": {Build: "v1.0.0", Since: time.Now()},
		"trial":    {Build: "b600", Since: time.Now(), Trial: "v1.2.0", TrialNode: "mac", TrialStart: time.Now(), Proven: time.Now().Add(-48 * time.Hour)},
	} {
		c := compatCluster(t, map[string]string{"pc": "b600", "mac": "v1.2.0"})
		c.rtCache.st, c.rtCache.stLoaded = was, true
		if got := c.settledTarget(ctx, "pc", "linux-x64-cpu", "b600"); got != "b600" || c.rtCache.st.Trial != "" {
			t.Errorf("%s: %q trial %q", name, got, c.rtCache.st.Trial)
		}
		c.rtCache.st = was
		if got, err := c.poolBuild(ctx, []string{"pc"}); err != nil || got != "b600" {
			t.Errorf("%s, pool: %q %v", name, got, err)
		}
	}
	// A version tag that a plain node really runs is left alone.
	c := compatCluster(t, map[string]string{"pc": "v1.2.0"})
	c.rtCache.st, c.rtCache.stLoaded = settledState{Build: "v1.2.0", Since: time.Now()}, true
	if got := c.settledTarget(ctx, "pc", "linux-x64-cpu", "v1.2.0"); got != "v1.2.0" {
		t.Errorf("a real version tag: %q", got)
	}
}

func TestPoolBuildWithCompatNodes(t *testing.T) {
	compatGitHub(t, []string{"b700"}, []string{"v1.2.0"}, []string{"v1.2.0", "v1.1.0"})
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		builds  map[string]string
		set     func(c *Controller)
		members []string
		want    string
		err     string
	}{
		{"both kinds, on what the main node runs", map[string]string{"jetson": "v1.1.0"}, nil, []string{"jetson", "mac"}, "v1.1.0", ""},
		{"settled on different builds: the newer", map[string]string{"jetson": "v1.1.0", "mac": "v1.2.0"}, nil, []string{"jetson", "mac"}, "v1.2.0", ""},
		{"the newer one failed on the other", map[string]string{"jetson": "v1.1.0", "mac": "v1.2.0"}, func(c *Controller) {
			c.rtCache.st.track(jetsonVariant).fail("v1.2.0", "x")
		}, []string{"jetson", "mac"}, "v1.1.0", ""},
		{"nothing installed: the newest", nil, nil, []string{"jetson", "mac"}, "v1.2.0", ""},
		{"a settled build that is gone", map[string]string{"jetson": "v1.0.0"}, nil, []string{"jetson", "mac"}, "v1.2.0", ""},
		{"with a plain node", map[string]string{"pc": "b600", "jetson": "v1.1.0"}, nil, []string{"pc", "jetson"}, "", "can only pool with others that need it"},
		{"with a plain helper", map[string]string{"pc": "b600", "jetson": "v1.1.0"}, nil, []string{"jetson", "pc"}, "", "can only pool with others that need it"},
		{"a build held in Settings", map[string]string{"jetson": "v1.1.0"}, func(c *Controller) { c.settings.LlamaBuild = "b650" }, []string{"jetson", "jetson2"}, "v1.1.0", ""},
		{"a build held in Settings, mixed", nil, func(c *Controller) { c.settings.LlamaBuild = "b650" }, []string{"pc", "jetson"}, "", "held in Settings (b650)"},
		{"a build held in Settings, plain nodes", nil, func(c *Controller) { c.settings.LlamaBuild = "b650" }, []string{"pc"}, "b650", ""},
	} {
		c := compatCluster(t, tc.builds)
		if tc.set != nil {
			tc.set(c)
		}
		got, err := c.poolBuild(ctx, tc.members)
		if got != tc.want || tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %q %v, want %q %q", tc.name, got, err, tc.want, tc.err)
		}
	}
}

// A pool's settled build past the recent list is checked for a file per member.
func TestPoolSettledBuildPastTheListLacksAFile(t *testing.T) {
	compatGitHub(t, []string{"b700"}, nil, nil)
	c := compatCluster(t, map[string]string{"pc": "b600"})
	c.nodes["win"] = &NodeRec{ID: "win", Hello: &Hello{OS: "windows", Arch: "amd64"}} // the stub publishes nothing for Windows
	if got, err := c.poolBuild(context.Background(), []string{"pc", "win"}); err == nil {
		t.Errorf("picked %q, which has no Windows build", got)
	}
}

func TestCompatPin(t *testing.T) {
	compatGitHub(t, []string{"b700"}, []string{"v1.2.0"}, nil)
	c := compatCluster(t, nil)
	ctx := context.Background()
	for _, tc := range [][3]string{{"b700", "v1.1.0", "v1.1.0"}, {"b700", "", ""}, {"v1.2.0", "v1.1.0", "v1.2.0"}} {
		if got := c.compatPin(ctx, tc[0], jetsonVariant, tc[1]); got != tc[2] {
			t.Errorf("held to %s on %q: %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

// The build a node runs is found by name once the release list no longer reaches it.
func TestCompatBuildFetchedByName(t *testing.T) {
	compatGitHub(t, []string{"b700"}, []string{"v1.2.0"}, []string{"v1.1.0"})
	c := compatCluster(t, nil)
	_, err := c.ensureRuntimeBuild(context.Background(), jetsonVariant, "v1.1.0")
	if err == nil || !strings.HasPrefix(err.Error(), "download ") { // the stub's file address does not exist
		t.Errorf("v1.1.0: %v, want it found and its download tried", err)
	}
	_, err = c.ensureRuntimeBuild(context.Background(), jetsonVariant, "b700")
	if _, ok := err.(*noBuildError); !ok {
		t.Errorf("b700: %v", err)
	}
}

func TestCompareBuilds(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		newer bool
	}{{"b10", "b9", true}, {"b9", "b10", false}, {"v1.10.0", "v1.9.0", true}, {"v1.1.0", "v1.1.1", false}, {"v1.1.0", "v1.1.0", false}, {"v1.1.0", "b9", true}, {"x", "x", false}} {
		if got := buildNewer(tc.a, tc.b); got != tc.newer {
			t.Errorf("buildNewer(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

// A lookup that failed says nothing about whether the build exists.
func TestCompatLookupFailureIsNotAMissingBuild(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases") {
			w.Write([]byte("[]"))
			return
		}
		http.Error(w, "rate limit", http.StatusForbidden)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	_, err := compatCluster(t, nil).ensureRuntimeBuild(context.Background(), jetsonVariant, "v1.1.0")
	if _, ok := err.(*noBuildError); ok || err == nil {
		t.Errorf("got %v", err)
	}
}

// The first compatible build has no trial. When it does not run, an older one is taken and it is not tried again.
func TestFirstCompatBuildThatDoesNotRun(t *testing.T) {
	compatGitHub(t, nil, []string{"v1.2.0", "v1.1.0"}, nil)
	c := compatCluster(t, nil)
	ctx := context.Background()
	for i, want := range []string{"v1.2.0", "v1.1.0", "v1.2.0"} { // all failed: there is nothing better than the newest
		if got := c.settledTarget(ctx, "mac", oldMacVariant, ""); got != want {
			t.Fatalf("try %d: %q, want %q", i, got, want)
		}
		c.settledFailNode("mac", oldMacVariant, want, "it did not run")
	}
}

// A node that runs its settled build needs no GitHub, and no failed operation is recorded at its loads.
func TestCompatNodeOnItsBuildFetchesNothing(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	defer gone.Close()
	t.Setenv("OUTPOST_GITHUB_API", gone.URL)
	c := compatCluster(t, map[string]string{"mac": "v1.1.0"})
	setConns(c, map[string]*nodeConn{"mac": {}})
	clearOps(c)
	if err := c.installRuntimeOn(context.Background(), "mac", ""); err != nil || len(c.opsViewLocked()) != 0 {
		t.Errorf("%v, operations %v", err, c.opsViewLocked())
	}
}

func TestSettledActionsMoveCompatBuilds(t *testing.T) {
	c := compatCluster(t, nil)
	c.rtCache.stLoaded = true
	st := &c.rtCache.st
	st.Build = "b600"
	own := st.track(jetsonVariant)
	own.Build, own.Trial, own.Proven = "v1.1.0", "v1.2.0", time.Now()
	if err := c.settledAction("promote"); err != nil || own.Build != "v1.2.0" || st.Build != "b600" {
		t.Errorf("promote: %v, compatible %s, shared %s", err, own.Build, st.Build)
	}
	if err := c.settledAction("promote"); err == nil {
		t.Error("nothing left to promote, but no error")
	}
	st.Trial = "b700"
	if err := c.settledAction("update"); err != nil || !own.Force || st.Force {
		t.Errorf("update: %v, compatible %v, shared %v", err, own.Force, st.Force)
	}
}

// llama.cpp stopped publishing a file for Intel Macs, so one with AVX2 had nothing to install, and one that ran an old
// upstream build would never have moved on. Both get the newest compatible build, whatever the other nodes run.
func TestIntelMacWithAVX2GetsACompatibleBuild(t *testing.T) {
	compatGitHub(t, []string{"b700", "b690"}, []string{"v1.2.0"}, []string{"v1.2.0"})
	c := compatCluster(t, map[string]string{"pc": "b700"})
	c.settledTarget(context.Background(), "pc", "linux-x64-cpu", "b700")
	for name, on := range map[string]*RuntimeInfo{"new": nil, "on an upstream build": {Build: "b600", Variant: "macos-x64"}} {
		h := &Hello{OS: "darwin", Arch: "amd64", Runtime: on}
		c.nodes["newmac"] = &NodeRec{ID: "newmac", Name: "newmac", Hello: h}
		v, _ := nodeVariant(h)
		got := c.settledTarget(context.Background(), "newmac", v, on.buildOn(v))
		if got != "v1.2.0" {
			t.Errorf("%s: %s %q, want the compatible build v1.2.0", name, v, got)
		}
		rels, err := c.latestReleases(context.Background(), false)
		if err != nil {
			t.Fatal(err)
		}
		if file, _, _ := assetFor(rels, v, got); file == "" {
			t.Errorf("%s: %s has no file for %s", name, got, v)
		}
	}
	if got := c.settledTarget(context.Background(), "pc", "linux-x64-cpu", "b700"); got != "b700" {
		t.Errorf("the plain node: %q, want b700", got)
	}
}
