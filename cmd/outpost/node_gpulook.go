package main

// A node that finds no graphics card looks again by itself. One look can miss a card that is there: a driver that is
// still starting, or a read right after an update that comes back empty. The node then loaded its model on the processor
// and stayed there until somebody restarted it, and the controller replaced its llama.cpp build with the one for
// machines without a card. So a node remembers the cards it had last, on disk: while they are missing it says so in its
// hello (the controller then keeps the build, gpu_unused.go) and goes on looking.
//
// Only a node that finds no card at all looks again. One card of several that comes late is not noticed.

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// gpuLookWaits are the waits between two looks. A node that never had a card stops after them; one that had goes on at
// the last one.
var gpuLookWaits = swappableOf([]time.Duration{3 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 2 * time.Minute, 5 * time.Minute})

// gpuMemory is what a node knows of its graphics cards beyond the last look.
type gpuMemory struct {
	mu       sync.Mutex
	known    []GPUInfo // the cards of the last look that found any
	found    bool      // the last look found one
	looking  bool      // a look has been booked (look)
	saidNone bool      // a hello was made without a card since the last look that found one
	none     bool      // the last look found no card at all, not merely not every one
	trouble  string    // why the last hello sent said a card cannot be used (hw_trouble.go)
	smiTold  string    // what nvidia-smi said was wrong when that was last looked at
}

// troubleChanged says, once, that nvidia-smi says something else than at the last hello.
func (g *gpuMemory) troubleChanged() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := smiSays()
	changed := s != g.smiTold
	g.smiTold = s
	return changed
}

// lost says whether this node has a card that it cannot find or use now.
func (g *gpuMemory) lost() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.none && (len(g.known) > 0 || g.trouble != "")
}

func gpuMemoryPath(dataDir string) string { return filepath.Join(dataDir, "graphics-cards.json") }

// start reads what is remembered and takes the first look. runNode calls it before anything loads a model. One look runs
// at a time: where a hello has already booked one (said), that one does.
func (g *gpuMemory) start(n *Node) {
	if b, err := os.ReadFile(gpuMemoryPath(n.dataDir)); err == nil {
		var known []GPUInfo
		if json.Unmarshal(b, &known) == nil {
			g.mu.Lock()
			g.known = known
			g.mu.Unlock()
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.looking {
		g.looking = true
		go g.look(n)
	}
}

// have says whether the last look found a card.
func (g *gpuMemory) have() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.found
}

// said notes the cards that go into a hello, and why a card cannot be used, and returns the ones that are missing:
// those remembered, when there are none. While a card cannot be used, what is remembered stays as it was.
func (g *gpuMemory) said(n *Node, gpus []GPUInfo, trouble string) []GPUInfo {
	if len(gpus) > 0 && trouble == "" {
		g.saw(n, gpus)
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.found, g.none = false, len(gpus) == 0
	if g.none {
		g.saidNone = true
	}
	if (len(g.known) > 0 || trouble != "") && !g.looking { // it had one when the node started
		g.looking = true
		go g.look(n)
	}
	if !g.none {
		return nil
	}
	return slices.Clone(g.known)
}

// sent notes a hello that went to the controller: what it said is what a later change is measured against. A hello that
// is only built, to read the hardware, tells nobody.
func (g *gpuMemory) sent(h Hello) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h.GPUTrouble != "" && h.GPUTrouble != g.trouble {
		log.Printf("graphics card not usable: %s", h.GPUTrouble)
	}
	g.trouble, g.smiTold = h.GPUTrouble, h.smiSaid
}

// saw remembers the cards of a look that found some.
func (g *gpuMemory) saw(n *Node, gpus []GPUInfo) {
	g.mu.Lock()
	same := slices.Equal(g.known, gpus)
	g.known, g.found, g.none = slices.Clone(gpus), true, false
	g.mu.Unlock()
	if same {
		return
	}
	b, _ := json.Marshal(gpus)
	if err := writeFileAtomic(gpuMemoryPath(n.dataDir), b, 0o600); err != nil {
		log.Printf("the graphics cards of this node could not be noted: %v", explainErr(err))
	}
}

// look looks for a graphics card until there is one that can be used, and tells the controller when a hello went out
// without it.
func (g *gpuMemory) look(n *Node) {
	for i := 0; ; i++ {
		hw := detectHardware()
		gpus := hw.GPUs
		if len(gpus) > 0 && hw.GPUTrouble == "" {
			g.saw(n, gpus)
			g.mu.Lock()
			tell := g.saidNone || g.trouble != ""
			g.saidNone, g.trouble, g.looking = false, "", tell
			g.mu.Unlock()
			if !tell {
				return
			}
			log.Printf("graphics card found: %s", gpuNames(gpus))
			n.resendHello() // the sampler follows it, too
			i = 0           // that hello looked by itself: see that it found the card as well
		} else {
			g.mu.Lock()
			known, trouble := g.known, g.trouble
			g.found, g.none = false, len(gpus) == 0
			if len(known) == 0 && hw.GPUTrouble == "" && trouble == "" && i >= len(gpuLookWaits.get()) {
				g.looking = false
				g.mu.Unlock()
				return // this machine has none
			}
			g.mu.Unlock()
			switch {
			case hw.GPUTrouble != trouble:
				n.resendHello() // another reason than the one told, or none told yet
			case i == 0 && len(known) > 0 && len(gpus) == 0:
				why := firstNonEmpty(hw.GPUTrouble, gpuReadTrouble())
				if why != "" {
					why = " (" + why + ")"
				}
				log.Printf("no graphics card found%s, and this node had %s: looking again", why, gpuNames(known))
			}
		}
		waits := gpuLookWaits.get()
		time.Sleep(waits[min(i, len(waits)-1)])
	}
}

func gpuNames(gpus []GPUInfo) string {
	var names []string
	for _, g := range gpus {
		names = append(names, firstNonEmpty(g.Name, "a graphics card"))
	}
	return strings.Join(names, ", ")
}
