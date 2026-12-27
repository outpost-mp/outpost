//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// lateGPU is a machine with one AMD card that is not seen until show is called.
func lateGPU(t *testing.T) (show, hide func()) {
	t.Helper()
	fakeDRM(t, []map[string]string{{"vendor": "0x1002", "mem_info_vram_total": "17179869184"}})
	class := filepath.Dir(drmCards.get())
	move := func(from, to string) func() {
		return func() {
			t.Helper()
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
		}
	}
	show, hide = move(class+".gone", class), move(class, class+".gone")
	hide()
	was := gpuLookWaits
	gpuLookWaits = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond}
	t.Cleanup(func() { gpuLookWaits = was })
	return show, hide
}

func (g *gpuMemory) idle() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.looking
}

func rememberGPU(t *testing.T, n *Node) {
	t.Helper()
	b, _ := json.Marshal([]GPUInfo{{Name: "Card One", Vendor: "amd", VRAMBytes: 16 << 30}})
	if err := os.WriteFile(gpuMemoryPath(n.dataDir), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The fault from a real cluster: the first look after an update found no card. The node loaded its model on the
// processor and stayed there until it was restarted by hand.
func TestNodeFindsItsGraphicsCardLater(t *testing.T) {
	show, _ := lateGPU(t)
	s, sent, _ := loadedStartNode(t) // loaded while there is no card to see
	n := s.Node
	rememberGPU(t, n)
	n.gpus.start(n)
	h := n.hello()
	if len(h.GPUs) != 0 || len(h.MissingGPUs) != 1 || h.MissingGPUs[0].Name != "Card One" {
		t.Fatalf("the hello should name the card that is missing: GPUs %v, missing %v", h.GPUs, h.MissingGPUs)
	}
	if hb := n.buildHeartbeat(); hb.LoadedWithoutGPU {
		t.Fatal("there is no card yet, so nothing is won by loading the model again")
	}
	time.Sleep(200 * time.Millisecond) // longer than all waits: a node that had a card goes on looking
	show()
	waitUntil(t, "the look to end", n.gpus.idle)
	told := false
	for _, e := range sent() {
		var h Hello
		if e.Type == "node.hello_update" && json.Unmarshal(e.Body, &h) == nil && len(h.GPUs) == 1 && len(h.MissingGPUs) == 0 {
			told = true
		}
	}
	if !told {
		t.Error("the controller was not told of the card")
	}
	if hb := n.buildHeartbeat(); !hb.LoadedWithoutGPU || hb.LoadedModel != "m" {
		t.Errorf("the heartbeat should say that %q was loaded without the card", hb.LoadedModel)
	}
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048})
	if hb := n.buildHeartbeat(); hb.LoadedWithoutGPU || !hb.InferenceRdy {
		t.Errorf("after the next load: without the card %v, ready %v", hb.LoadedWithoutGPU, hb.InferenceRdy)
	}
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048, GPUFailed: true})
	if hb := n.buildHeartbeat(); !hb.LoadedWithoutGPU {
		t.Error("a model that stands in for a failed load on the card should be reported, so that the card is tried again")
	}
}

// A card that a later hello misses is looked for again, although the node had found it at the start.
func TestNodeLooksAgainWhenAHelloMissesTheCard(t *testing.T) {
	show, hide := lateGPU(t)
	show()
	n := testNode(t)
	n.gpus.start(n)
	waitUntil(t, "the look to end", n.gpus.idle)
	hide()
	if h := n.hello(); len(h.MissingGPUs) != 1 {
		t.Fatalf("missing: %v", h.MissingGPUs)
	}
	if n.gpus.have() || n.gpus.idle() {
		t.Error("the node should be looking for its card")
	}
	show()
	waitUntil(t, "the card to be found again", func() bool { return n.gpus.idle() && n.gpus.have() })
}

// A machine without a card stops looking, and says nothing of a missing one.
func TestNodeWithoutACardStopsLooking(t *testing.T) {
	lateGPU(t)
	n := testNode(t)
	n.gpus.start(n)
	if h := n.hello(); h.MissingGPUs != nil {
		t.Errorf("missing: %v", h.MissingGPUs)
	}
	waitUntil(t, "the look to end", n.gpus.idle)
	if _, err := os.Stat(gpuMemoryPath(n.dataDir)); err == nil {
		t.Error("nothing was found, so nothing should be remembered")
	}
}

// A model that was loaded on the card, and whose server is started again while the card is away, runs on the
// processor. Once the card is back the node says so, and the controller loads the model again.
func TestAServerStartedAgainWithoutItsCard(t *testing.T) {
	show, hide := lateGPU(t)
	show()
	s, _, _ := loadedStartNode(t)
	n := s.Node
	n.gpus.start(n)
	waitUntil(t, "the first look to end", n.gpus.idle)
	s.llama.mu.Lock()
	s.llama.blind = false // loaded with the card
	epoch := s.llama.epoch
	s.llama.mu.Unlock()
	if hb := n.buildHeartbeat(); hb.LoadedWithoutGPU {
		t.Fatal("the model was loaded with its card")
	}
	s.llama.cardLook(epoch)
	if hb := n.buildHeartbeat(); hb.LoadedWithoutGPU {
		t.Fatal("the card is there: a server started again uses it")
	}
	hide()
	s.llama.cardLook(epoch) // as startAlone does before it starts the server again
	if hb := n.buildHeartbeat(); hb.LoadedWithoutGPU {
		t.Fatal("there is no card yet, so nothing is won by loading the model again")
	}
	show()
	waitUntil(t, "the look to end", n.gpus.idle)
	if hb := n.buildHeartbeat(); !hb.LoadedWithoutGPU {
		t.Error("the card is back and the model still runs without it: the heartbeat should say so")
	}
	s.llama.cardLook(epoch + 1) // of a server that was replaced meanwhile
}
