package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var testCard = GPUInfo{Name: "Card One", Vendor: "amd", VRAMBytes: 16 << 30, Backend: "vulkan"}

// While a card is only missing, its build stays: replacing it kept the node on the processor also after the card was back.
func TestBuildStaysWhileTheCardIsMissing(t *testing.T) {
	win := Hello{OS: "windows", Arch: "amd64", VulkanAvailable: true}
	lin := Hello{OS: "linux", Arch: "amd64", Glibc: "2.39", VulkanAvailable: true}
	for _, tc := range []struct {
		name    string
		h       Hello
		has     string
		missing bool
		change  func(*Hello)
		want    string
	}{
		{"missing", win, "win-x64-vulkan", true, nil, "win-x64-vulkan"},
		{"missing, on CUDA", win, "win-x64-cuda", true, nil, "win-x64-cuda"},
		{"missing, CUDA did not install", win, "win-x64-cuda", true, func(h *Hello) { h.CUDABlocked = true }, "win-x64-vulkan"},
		{"missing, on the processor's build already", win, "win-x64-cpu", true, nil, "win-x64-cpu"},
		{"never had one", win, "win-x64-vulkan", false, nil, "win-x64-cpu"},
		{"back", win, "win-x64-cpu", false, func(h *Hello) { h.GPUs = []GPUInfo{testCard} }, "win-x64-vulkan"},
		{"Linux", lin, "linux-x64-vulkan", true, nil, "linux-x64-vulkan"},
		{"Linux, driver gone too", lin, "linux-x64-vulkan", true, func(h *Hello) { h.VulkanAvailable = false }, "linux-x64-cpu"},
	} {
		h := tc.h
		h.Runtime, h.SDRuntime = &RuntimeInfo{Variant: tc.has}, &RuntimeInfo{Variant: tc.has}
		if tc.missing {
			h.MissingGPUs = []GPUInfo{testCard}
		}
		if tc.change != nil {
			tc.change(&h)
		}
		if got, _ := nodeVariant(&h); got != tc.want {
			t.Errorf("%s: llama.cpp %s, want %s", tc.name, got, tc.want)
		}
		if got, _ := sdVariant(&h); got != tc.want {
			t.Errorf("%s: stable-diffusion.cpp %s, want %s", tc.name, got, tc.want)
		}
	}
	if v, _ := nodeVariant(&Hello{OS: "windows", Arch: "amd64", MissingGPUs: []GPUInfo{testCard}}); v != "win-x64-cpu" {
		t.Errorf("a node with no llama.cpp yet gets %s", v)
	}
}

// slowNode is node "a" with a graphics card, whose model m runs on the build for machines without one.
func slowNode(t *testing.T) (*Controller, *loadNode) {
	t.Helper()
	c, g := loadFixture(t)
	c.jobs = map[string]*JobRec{}
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "m", Ctx: 4096}
	g.hello(func(h *Hello) {
		h.Models, h.GPUs, h.VulkanAvailable = []ModelInfo{{Name: "m"}}, []GPUInfo{testCard}, true
	})
	c.settings.LlamaBuild = "b200"
	v := "linux-x64-vulkan"
	dir := filepath.Join(c.runtimeDir(), v)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := &RuntimeRec{Build: "b200", Variant: v, Repo: llamaDefaultRepo, Archive: "llama-b200.tar.gz"}
	if err := os.WriteFile(filepath.Join(dir, rec.Archive), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.saveKeptRec(rec)
	return c, g
}

func beat(t *testing.T, c *Controller, hb Heartbeat) {
	t.Helper()
	b, err := json.Marshal(hb)
	if err != nil {
		t.Fatal(err)
	}
	c.handleNodeMessage("a", &Envelope{Type: "node.heartbeat", Body: b})
}

func settled(t *testing.T, c *Controller) {
	t.Helper()
	waitUntil(t, "the load to end", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.pipelines["a"] == nil
	})
}

func (g *loadNode) loads() []string {
	return slices.DeleteFunc(g.told(), func(s string) bool { return !strings.HasPrefix(s, "model.load") && !strings.HasPrefix(s, "runtime") })
}

// The second half of the fault: the card was back, and the model stayed on the processor's build until its next load.
func TestModelMovesToTheCardThatIsBack(t *testing.T) {
	up := Heartbeat{LoadedModel: "m", InferenceRdy: true}
	c, g := slowNode(t)
	beat(t, c, up)
	settled(t, c)
	if got, want := g.loads(), []string{"runtime.install b200", "model.load m"}; !slices.Equal(got, want) {
		t.Fatalf("the node was told %q, want %q", got, want)
	}
	c.mu.Lock()
	v := c.nodes["a"].Hello.Runtime.Variant
	c.mu.Unlock()
	if v != "linux-x64-vulkan" {
		t.Errorf("the node runs %s", v)
	}
	beat(t, c, up)
	settled(t, c)
	if n := len(g.loads()); n != 2 {
		t.Errorf("a model on the card was loaded again: %q", g.loads())
	}

	// The build was right all along, and only the load was made without the card.
	c, g = slowNode(t)
	g.hello(func(h *Hello) { h.Runtime = &RuntimeInfo{Build: "b200", Variant: "linux-x64-vulkan"} })
	blind := up
	blind.LoadedWithoutGPU = true
	beat(t, c, blind)
	settled(t, c)
	if got := g.loads(); !slices.Equal(got, []string{"model.load m"}) {
		t.Errorf("the node was told %q", got)
	}
	beat(t, c, blind) // it says so still: not again at once
	settled(t, c)
	if got := g.loads(); len(got) != 1 {
		t.Errorf("loaded again within the hour: %q", got)
	}
	c.mu.Lock()
	c.liveLocked("a").gpuTry = time.Now().Add(-gpuTryWait - time.Minute)
	c.mu.Unlock()
	beat(t, c, blind)
	settled(t, c)
	if got := g.loads(); len(got) != 2 {
		t.Errorf("not tried again after an hour: %q", got)
	}
}

func TestModelIsNotMovedWhileTheNodeIsInUse(t *testing.T) {
	for name, set := range map[string]func(*Controller, *Heartbeat){
		"answering":            func(_ *Controller, hb *Heartbeat) { hb.InferenceBusy = 1 },
		"a job":                func(_ *Controller, hb *Heartbeat) { hb.RunningJobs = []string{"j"} },
		"a job on its way":     func(c *Controller, _ *Heartbeat) { c.jobs["j"] = &JobRec{ID: "j", NodeID: "a", Status: "dispatched"} },
		"a call holds it":      func(c *Controller, _ *Heartbeat) { c.liveLocked("a").reserved = 1 },
		"paused":               func(_ *Controller, hb *Heartbeat) { hb.Paused = true },
		"a game":               func(_ *Controller, hb *Heartbeat) { hb.GPUYielding = true },
		"still loading":        func(_ *Controller, hb *Heartbeat) { hb.InferenceRdy = false },
		"another model":        func(_ *Controller, hb *Heartbeat) { hb.LoadedModel = "other" },
		"an attached server":   func(_ *Controller, hb *Heartbeat) { hb.Engine = "vLLM" },
		"unloaded by a person": func(c *Controller, _ *Heartbeat) { c.nodes["a"].LoadPrefs = nil },
		"pooled":               func(c *Controller, _ *Heartbeat) { c.nodes["a"].Pool = []string{"b"} },
		"processor asked for":  func(c *Controller, _ *Heartbeat) { c.nodes["a"].LoadPrefs.GPULayers = "0" },
		"card still missing":   func(c *Controller, _ *Heartbeat) { c.nodes["a"].Hello.GPUs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			c, g := slowNode(t)
			hb := Heartbeat{LoadedModel: "m", InferenceRdy: true, LoadedWithoutGPU: true}
			c.mu.Lock()
			set(c, &hb)
			c.mu.Unlock()
			beat(t, c, hb)
			settled(t, c)
			if got := g.loads(); len(got) != 0 {
				t.Errorf("the node was told %q", got)
			}
		})
	}
}

// A card that does not take the model must not leave the node without one.
func TestModelStaysOnTheProcessorWhenTheCardFails(t *testing.T) {
	c, g := slowNode(t)
	c.nodes["a"].LoadPrefs.Loan = &TaskLoan{Task: "t1", Model: "m", At: time.Now(), Sent: true} // a task works with it
	g.mu.Lock()
	g.answer["model.load"] = func(b json.RawMessage) {
		var ml ModelLoad
		json.Unmarshal(b, &ml)
		if ml.Loan != nil {
			t.Error("the node was told of the task")
		}
		c.mu.Lock()
		c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: ml.GPULayers == "0"}
		c.mu.Unlock()
		if ml.GPULayers == "0" {
			g.report("model.load", "m", "ready", "")
			return
		}
		g.report("model.load", "m", "failed", "device lost")
	}
	g.mu.Unlock()
	beat(t, c, Heartbeat{LoadedModel: "m", InferenceRdy: true})
	settled(t, c)
	if got, want := g.loads(), []string{"runtime.install b200", "model.load m", "model.load m"}; !slices.Equal(got, want) {
		t.Errorf("the node was told %q, want %q", got, want)
	}
	var last ModelLoad
	g.body(t, "model.load", &last)
	if last.GPULayers != "0" || !last.GPUFailed || c.nodes["a"].LoadPrefs.GPULayers != "" {
		t.Errorf("last load: layers %q; kept settings: %q", last.GPULayers, c.nodes["a"].LoadPrefs.GPULayers)
	}
}

func TestMissingCardIsInTheHistoryOnce(t *testing.T) {
	c, _ := slowNode(t)
	say := func(h Hello) {
		b, _ := json.Marshal(h)
		c.handleNodeMessage("a", &Envelope{Type: "node.hello_update", Body: b})
	}
	gone := Hello{OS: "windows", Arch: "amd64", MissingGPUs: []GPUInfo{testCard}}
	say(gone)
	say(gone)
	say(Hello{OS: "windows", Arch: "amd64", GPUs: []GPUInfo{testCard}})
	var got []string
	c.nodeEventsStore().mu.Lock()
	for _, e := range c.nodeEv.events["a"] {
		got = append(got, e.Text)
	}
	c.nodeEventsStore().mu.Unlock()
	if len(got) != 2 || !strings.Contains(got[0], "not found: Card One") || !strings.Contains(got[1], "found again: Card One") {
		t.Errorf("history: %q", got)
	}
}

// A node that was away for a moment says nothing about its card: no load on the processor is sent.
func TestNodeAwayIsNotHeldAgainstTheCard(t *testing.T) {
	c, g := slowNode(t)
	g.hello(func(h *Hello) { h.Runtime = &RuntimeInfo{Build: "b200", Variant: "linux-x64-vulkan"} })
	c.mu.Lock()
	c.liveLocked("a").mail = &mailBox{run: "r1"}
	c.mu.Unlock()
	g.mu.Lock()
	g.answer["model.load"] = func(json.RawMessage) { // Outpost restarts there in the middle of the load
		c.mu.Lock()
		c.liveLocked("a").mail = &mailBox{run: "r2"}
		c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m"}
		c.mu.Unlock()
	}
	g.mu.Unlock()
	beat(t, c, Heartbeat{LoadedModel: "m", InferenceRdy: true, LoadedWithoutGPU: true})
	settled(t, c)
	if got := g.loads(); !slices.Equal(got, []string{"model.load m"}) {
		t.Errorf("the node was told %q", got)
	}
}

// While an update is checked, the check asks the model a question: loading it then made a good update look bad.
func TestModelIsNotMovedDuringAnUpdateCheck(t *testing.T) {
	c, g := slowNode(t)
	up := Heartbeat{LoadedModel: "m", InferenceRdy: true}
	for _, st := range []string{"canary", "checking", "rolling"} {
		c.mu.Lock()
		c.rollout = &rolloutState{State: st}
		c.mu.Unlock()
		beat(t, c, up)
		settled(t, c)
	}
	if got := g.loads(); len(got) != 0 {
		t.Fatalf("the node was told %q", got)
	}
	c.mu.Lock()
	c.rollout.State = "done"
	c.mu.Unlock()
	beat(t, c, up)
	settled(t, c)
	if got := g.loads(); len(got) != 2 {
		t.Errorf("after the update: %q", got)
	}
}

// The build for the card does not run on the node: the model that works is left alone.
func TestModelIsLeftAloneWithoutABuildForTheCard(t *testing.T) {
	was := gpuBuildWait
	gpuBuildWait = 200 * time.Millisecond
	t.Cleanup(func() { gpuBuildWait = was })
	c, g := slowNode(t)
	g.fails("runtime.install", "runtime", "linux-x64-vulkan", "it does not start here")
	beat(t, c, Heartbeat{LoadedModel: "m", InferenceRdy: true})
	settled(t, c)
	if got := g.loads(); slices.Contains(got, "model.load m") || len(got) == 0 {
		t.Errorf("the node was told %q", got)
	}
}
