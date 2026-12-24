package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// "load X on node" from chat: names from the catalog, the plan, and when a typed /load still asks.

func TestFindLoadModelLibraryThenCatalog(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	id := "qwen2.5-coder-7b-q4km"
	if pk, why := c.findLoadModel(id); pk == nil || !pk.catalog || !pk.direct || pk.bytes == 0 {
		t.Fatalf("catalog pick: %+v (%s)", pk, why)
	}
	if pk, why := c.findLoadModel("qwen"); pk != nil || !strings.Contains(why, "more than one catalog model") {
		t.Fatalf("ambiguous: %+v %q", pk, why)
	}
	if pk, why := c.findLoadModel("no-such-model-xyz"); pk != nil || !strings.Contains(why, "library or the catalog") {
		t.Fatalf("unknown: %+v %q", pk, why)
	}
	libModel(c, id, false)
	if pk, why := c.findLoadModel(id); pk == nil || pk.catalog || pk.direct {
		t.Fatalf("library pick: %+v (%s)", pk, why)
	}
	// The library wins: a short name that matches one library model loads it, not a catalog look-alike.
	if pk, _ := c.findLoadModel("qwen"); pk == nil || pk.name != id {
		t.Fatalf("library first: %+v", pk)
	}
}

func TestPlanNamedLoadAndNote(t *testing.T) {
	c := switchCtl(bigCPU(), "old-model")
	c.nodes["n"].ChatSwitch = bp(false) // a named load does not need Auto switching allowed
	pk, _ := c.findLoadModel("qwen2.5-coder-7b-q4km")
	p, why := c.planNamedLoad("n", pk)
	if p == nil || !p.Download || p.Prev != "old-model" || len(p.Removals) != 0 {
		t.Fatalf("plan: %+v (%s)", p, why)
	}
	note := loadNote(p, pk)
	if !strings.Contains(note, "added to the library") || !strings.Contains(note, "Hugging Face") || !strings.Contains(note, "replaces what is loaded there now (old-model)") {
		t.Fatalf("note: %q", note)
	}
	// No room and nothing that may go: refused with a reason, never a plan that would fail.
	c.nodes["n"].Hello.ModelsFreeBytes = 1 << 20
	if p, why := c.planNamedLoad("n", pk); p != nil || !strings.Contains(why, "no room") {
		t.Fatalf("full disk: %+v %q", p, why)
	}
}

func TestTypedLoadAsksWhenItDownloadsOrReplaces(t *testing.T) {
	c, a, _ := clusterFixture(t)
	c.nodes["n"].Hello = bigCPU()
	c.catShapes = fakeCatalogShapes()
	req := httptest.NewRequest("POST", "/", nil)
	// A catalog model while m is loaded: download and replace, so even the typed command asks. Skip = nothing done.
	card := answerCard(t, c, a, "no")
	out := c.runCommand(req, a, "/load qwen2.5-coder-7b-q4km on gpu-box")
	got := <-card
	if out != actionDeclined || !strings.Contains(got, "Load a model on gpu-box?") || !strings.Contains(got, "Qwen") {
		t.Fatalf("out %q, card %q", out, got)
	}
	c.mu.Lock()
	_, added := c.models["qwen2.5-coder-7b-q4km"]
	c.mu.Unlock()
	if added {
		t.Fatal("a skipped load added the model to the library")
	}
	if out := c.runCommand(req, a, "/load qwen2.5-coder-7b-q4km"); !strings.HasPrefix(out, "Usage: /load") {
		t.Fatalf("no node: %q", out)
	}
	// Already on the disk and nothing loaded: the typed command is the OK, no card.
	c.peekLiveLocked("n").hb.LoadedModel = ""
	c.models["m"].Ctx = 4096
	c.nodes["n"].Hello.Models = []ModelInfo{{Name: "m", Bytes: 2e9}}
	plan, why := c.planNamedLoad("n", &loadPick{name: "m", label: "Model M", bytes: 2e9})
	if plan == nil || plan.Download || plan.Prev != "" {
		t.Fatalf("on-disk plan: %+v (%s)", plan, why)
	}
	// The load goes on in the background. It finds no llama.cpp release to install and ends, without the internet.
	c.rtCache = &runtimeCache{releases: []ghRelease{}, checked: time.Now(), repo: llamaDefaultRepo, stLoaded: true,
		locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	ct := c.newClusterTools(a.ID, true, "")
	ct.asked = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // a card would return at once as not approved
	if out, _ := ct.loadModel(ctx, "Model M", "gpu-box"); !strings.HasPrefix(out, "Started loading Model M") {
		t.Fatalf("a typed load of a model on disk asked: %q", out)
	}
	waitUntil(t, "the background load to end", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.pipelines["n"] == nil
	})
}

func TestLoadCommandRunsInTheBackground(t *testing.T) {
	c, a, _ := clusterFixture(t)
	req := httptest.NewRequest("POST", "/", nil)
	c.appendCommand(req, a, "/load no-such-model-xyz on gpu-box")
	waitChatIdle(t, a, 2)
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.Messages) != 2 || a.Busy != "" || a.cancel != nil {
		t.Fatalf("messages %d, busy %q", len(a.Messages), a.Busy)
	}
	if m := a.Messages[1]; m.Cmd != "/load" || !strings.Contains(m.Text, "library or the catalog") {
		t.Fatalf("answer: %+v", m)
	}
}

// D2-4: helper models in the catalog (embedding, speech, reranker, decision) cannot write text, so a chat
// request to load one by its ID or label finds nothing.
func TestFindLoadModelSkipsHelperCatalogModels(t *testing.T) {
	c := switchCtl(bigCPU(), "")
	n := 0
	for _, e := range catalogNow() {
		if !(e.Embedding || e.Speech || e.Rerank || e.Decision) {
			continue
		}
		n++
		for _, name := range []string{e.ID, e.Label} {
			if pk, _ := c.findLoadModel(name); pk != nil {
				t.Errorf("%q can be loaded as a chat model: %+v", name, pk)
			}
		}
	}
	if pk, _ := c.findLoadModel("nemotron-3.5-decision-8b-q4"); pk != nil || n == 0 {
		t.Fatalf("decision model offered (%+v), or no helper model in the catalog (%d)", pk, n)
	}
}
