package main

import (
	"net/http"
	"strings"
	"testing"
)

// oldNode is a connected node on a release, with commands allowed.
func oldNode(version string) *NodeRec {
	return &NodeRec{ID: "n", Name: "attic", ExecEnabled: true, Hello: &Hello{AgentVersion: version}}
}

func TestNodeBefore(t *testing.T) {
	for _, tc := range []struct {
		have, since string
		want        bool
	}{
		{"0.8.8", "0.9.12", true},
		{"0.9.12", "0.9.12", false},
		{"0.10.0", "0.9.12", false}, // numbers, not text
		{"1.5.1", "1.5.2", true},
		{"1.5.10", "1.5.2", false},
		{"1.5.9-dev.412", "1.5.10", true},
		{"1.5.10-dev.3", "1.5.10", false}, // a branch build has what the release it is named after has
		{Version, "1.5.10", false},        // the controller's own version, also of a build made by hand
		{"", "1.5.10", false},
	} {
		if got := nodeBefore(&Hello{AgentVersion: tc.have}, tc.since); got != tc.want {
			t.Errorf("node %q before %s: %v", tc.have, tc.since, got)
		}
	}
	if nodeBefore(nil, "1.0.0") {
		t.Error("a node that never connected is not old")
	}
}

func TestVersionGap(t *testing.T) {
	c := newShotController("")
	c.dataDir = t.TempDir()
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: "m"}
	k := 40
	c.models = map[string]*ModelRec{"m": {Name: "m", Sampling: &Sampler{TopK: &k}}}
	gap := func(n *NodeRec) *versionGap { return c.versionGapLocked(n) }

	if gap(&NodeRec{}) != nil || gap(oldNode(Version)) != nil {
		t.Error("no gap without a version or on the same one")
	}
	if g := gap(oldNode("99.0.0")); g == nil || !g.Newer || g.Ignored != nil {
		t.Errorf("newer node: %+v", g)
	}

	n := oldNode("0.8.8")
	c.settings.LocalOnly = true
	n.StorageLimitGB = 10
	n.KeepFreeRAMGB = 2
	g := gap(n)
	if g == nil || g.Newer {
		t.Fatalf("old node: %+v", g)
	}
	all := strings.Join(g.Ignored, "; ")
	for _, w := range []string{"sandbox", "Local-only", "memory to keep free", "storage limit", "top-k and min-p set for m"} {
		if !strings.Contains(all, w) {
			t.Errorf("%q is not said: %s", w, all)
		}
	}

	// nothing is said about what is not set
	c.settings.LocalOnly, c.settings.Sandbox = false, "off"
	c.models = nil
	n.StorageLimitGB = 0
	n.KeepFreeRAMGB, n.KeepFreeVRAMGB = 0, 0
	if g := gap(n); g == nil || g.Ignored != nil {
		t.Errorf("nothing set: %+v", g)
	}
}

func TestLoadForNode(t *testing.T) {
	c := newShotController("")
	ask := ModelLoad{Name: "m", CPUMoe: moeOff, CacheType: cacheF8}
	for v, want := range map[string]ModelLoad{
		"1.3.18":       {Name: "m", CacheType: "q8_0"},
		"1.5.9":        {Name: "m", CPUMoe: moeOff, CacheType: "q8_0"},
		"1.5.10":       {Name: "m", CPUMoe: moeOff, CacheType: "q8_0"}, // did not know that Vulkan cannot run it
		"1.5.11":       ask,
		"1.5.1-dev.3":  {Name: "m", CacheType: "q8_0"}, // maybe from before it was merged
		"1.5.11-dev.3": {Name: "m", CPUMoe: moeOff, CacheType: "q8_0"},
		"1.5.12-dev.3": ask,
		Version:        ask,
	} {
		c.nodes["n"] = oldNode(v)
		if got := c.loadForNode("n", ask); got.CPUMoe != want.CPUMoe || got.CacheType != want.CacheType {
			t.Errorf("node %s: %+v", v, got)
		}
	}
	c.nodes["n"] = oldNode("0.8.8")
	if got := c.loadForNode("n", ModelLoad{CPUMoe: "12", CacheType: "f16"}); got.CPUMoe != "12" || got.CacheType != "f16" {
		t.Errorf("options an old node knows were changed: %+v", got)
	}
}

// What an old node would silently ignore is refused, with a word on what to do.
func TestOldNodeRefusals(t *testing.T) {
	c := newShotController("")
	c.dataDir = t.TempDir()
	c.nodes["n"] = oldNode("0.8.8")
	answerNode(t, c, "n", nil)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{id}/pause", c.handlePauseNodeDownload)
	mux.HandleFunc("POST /{id}/recheck", c.handleGPURecheck)
	for _, path := range []string{"/n/pause", "/n/recheck"} {
		c.nodes["n"].Hello.AgentVersion = "0.8.8"
		if code, b := gcall(t, mux, "POST", path, ""); code != 409 || !strings.Contains(string(b), "older Outpost") {
			t.Errorf("%s: %d %s", path, code, b)
		}
		c.nodes["n"].Hello.AgentVersion = "1.5.10"
		if _, b := gcall(t, mux, "POST", path, ""); strings.Contains(string(b), "older Outpost") {
			t.Errorf("%s on a node that can: %s", path, b)
		}
	}
}

func TestEmbeddingsSkipOldNodes(t *testing.T) {
	const gb = 1 << 30
	c := newShotController("")
	c.dataDir = t.TempDir()
	m := &ModelRec{Name: "embed", Files: []ModelFile{{Bytes: gb / 4}}}
	add := func(id, version string, cores int) {
		c.nodes[id] = &NodeRec{ID: id, Hello: &Hello{AgentVersion: version, RAMBytes: 32 * gb, CPU: CPUInfo{Cores: cores}, Runtime: &RuntimeInfo{Build: "b13600"}, Models: []ModelInfo{{Name: "embed"}}}}
		c.liveLocked(id).hb = &Heartbeat{RAMTotalBytes: 32 * gb}
		c.liveLocked(id).conn = &nodeConn{}
	}
	add("old", "0.18.0", 64)
	if id, err := c.auxNode(m, ""); err == nil || !strings.Contains(err.Error(), "older Outpost") {
		t.Errorf("only an old node: %q, %v", id, err)
	}
	add("new", "0.19.6", 2)
	if id, err := c.auxNode(m, ""); id != "new" || err != nil {
		t.Errorf("picked %q, %v", id, err)
	}
}
