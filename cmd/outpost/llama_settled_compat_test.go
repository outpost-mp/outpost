package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// relWith is a release with one archive per named variant.
func relWith(t *testing.T, tag string, variants ...string) ghRelease {
	t.Helper()
	type asset struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		URL  string `json:"browser_download_url"`
	}
	var as []asset
	for _, v := range variants {
		suffix, ok := runtimeAssets[v]
		if !ok {
			t.Fatalf("unknown variant %s", v)
		}
		as = append(as, asset{Name: "llama-" + tag + suffix, Size: 10, URL: "https://example.local/" + tag + "/" + v})
	}
	b, _ := json.Marshal(map[string]any{"tag_name": tag, "assets": as})
	var r ghRelease
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// PL-2: the settled build is one tag for every node, but compatible builds exist only for the tag that was
// newest when the weekly workflow ran. A node that needs one gets the newest compatible build at or below
// the settled tag, not a tag it can never install.
func TestSettledTargetForCompatibleBuildNode(t *testing.T) {
	const x64, compat, metal = "linux-x64-cpu", "macos-x64-compat", "macos-x64-compat-metal"
	rels := []ghRelease{ // newest first, compatible-only releases after the upstream ones (mergeCompat)
		relWith(t, "b520", x64),
		relWith(t, "b510", x64, compat),
		relWith(t, "b480", compat, metal),
		relWith(t, "b450", compat),
	}
	newC := func(settled string) *Controller {
		c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{},
			rtCache: &runtimeCache{releases: rels, checked: time.Now(), repo: llamaDefaultRepo, stLoaded: true,
				locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}}
		c.rtCache.st = settledState{Build: settled, Since: time.Now()} // settled today: no trial starts
		return c
	}
	ctx := context.Background()
	for _, tc := range []struct{ settled, variant, cur, want string }{
		{"b500", compat, "", "b480"},     // no compatible build of b500: the newest one below it
		{"b500", compat, "b450", "b480"}, // and a node on an older one moves up to it
		{"b500", compat, "b480", "b480"},
		{"b500", compat, "b510", "b510"}, // already ahead: not moved back
		{"b500", metal, "", "b480"},
		{"b470", metal, "", "b480"},  // none that old for this variant: the newest there is
		{"b440", compat, "", "b510"}, // likewise
		{"b510", compat, "", "b510"}, // the settled tag has one: unchanged
		{"b480", compat, "b450", "b480"},
		{"b500", x64, "", "b500"}, // other nodes keep the settled tag (asked for by name when unlisted)
	} {
		if got := newC(tc.settled).settledTarget(ctx, "a", tc.variant, tc.cur); got != tc.want {
			t.Errorf("settled %s, %s on %q: target %q, want %q", tc.settled, tc.variant, tc.cur, got, tc.want)
		}
	}
	// The target is one the controller can fetch.
	if name, _, _ := assetFor(rels, compat, newC("b500").settledTarget(ctx, "a", compat, "")); name == "" {
		t.Fatal("the target for a compatible-build node has no archive")
	}
}

// A pool with a member that needs a compatible build must not be given a settled tag that has none.
func TestPoolBuildWithCompatibleBuildMember(t *testing.T) {
	x64 := &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39"}
	old := &Hello{OS: "linux", Arch: "arm64", Glibc: "2.35"}
	vx, _ := nodeVariant(x64)
	vc, _ := nodeVariant(old)
	if vc != "linux-arm64-cpu-compat" {
		t.Fatalf("variant of an old arm64 node: %s", vc)
	}
	newC := func(rels []ghRelease) *Controller {
		c := &Controller{dataDir: t.TempDir(), settings: defaultSettings(),
			nodes: map[string]*NodeRec{"a": {ID: "a", Hello: x64}, "b": {ID: "b", Hello: x64}, "old": {ID: "old", Hello: old}},
			rtCache: &runtimeCache{releases: rels, checked: time.Now(), repo: llamaDefaultRepo, stLoaded: true,
				locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}}
		c.rtCache.st = settledState{Build: "b500", Since: time.Now()}
		return c
	}
	ctx := context.Background()
	rels := []ghRelease{relWith(t, "b520", vx), relWith(t, "b510", vx, vc)}
	if got, err := newC(rels).poolBuild(ctx, []string{"a", "old"}); err != nil || got != "b510" {
		t.Fatalf("pool with a compatible-build member: %q, %v; want b510 (the settled b500 has no such build)", got, err)
	}
	// Without such a member the unlisted settled tag is still used (it is fetched by name).
	if got, err := newC(rels).poolBuild(ctx, []string{"a", "b"}); err != nil || got != "b500" {
		t.Fatalf("plain pool: %q, %v; want the settled b500", got, err)
	}
	// No release has both: an error that says so, not a tag that cannot install.
	if got, err := newC([]ghRelease{relWith(t, "b520", vx), relWith(t, "b480", vc)}).poolBuild(ctx, []string{"a", "old"}); err == nil {
		t.Fatalf("no common build, but the pool was given %q", got)
	}
}
