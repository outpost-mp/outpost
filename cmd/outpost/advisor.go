package main

// Hardware advisor: reads the nodes and the model catalog and says which bigger models the cluster
// cannot run well yet and what memory would fix that. Read-only advice; every number is an estimate
// from the same fit rules as the Models page (model_fit.go), so it says nothing about speed.

import (
	"fmt"
	"sort"
	"strings"
)

// advisorNode is the memory of one node as the advisor sees it.
type advisorNode struct {
	Name    string
	VRAM    int64 // usable GPU memory as llama.cpp will use it (0 for CPU-only and Apple Silicon)
	RAM     int64
	CanGPU  bool // a graphics card could be added or swapped (false for Apple Silicon, where memory is shared)
	HasCard bool // the node has a GPU that is already counted in VRAM
	Build   int  // the newest llama.cpp build it can get, when that is limited (model_needs.go); 0 is any
}

// Advice is one model the cluster cannot run well and the cheapest change that would help.
type Advice struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Bytes   int64  `json:"bytes"`
	Fit     string `json:"fit"` // best fit today: no, ram, split
	Node    string `json:"node,omitempty"`
	AddRAM  int    `json:"add_ram_gb,omitempty"`  // GB of RAM that lets it run at all (slowly) on Node
	AddVRAM int    `json:"add_vram_gb,omitempty"` // GB of GPU memory that lets it run fully on a GPU
	VNode   string `json:"vram_node,omitempty"`
	Text    string `json:"text"`
}

func ceilGB(b int64) int {
	g := int((b + (1 << 30) - 1) >> 30)
	if g < 1 {
		g = 1
	}
	return g
}

// adviceFor builds the advice list. A model is worth advising on only when it is bigger than the
// biggest one that already runs well (fully on a GPU, or from RAM when the cluster has no GPU); the nearest few steps up are returned.
func adviceFor(catalog []CatalogEntry, shapes map[string]*ModelShape, nodes []advisorNode, limit int) []Advice {
	if len(nodes) == 0 {
		return []Advice{}
	}
	type cand struct {
		e    CatalogEntry
		need memNeed
		fit  string
		able []advisorNode
	}
	var cands []cand
	anyGPU := false
	for _, n := range nodes {
		anyGPU = anyGPU || n.VRAM > 0
	}
	var fastBytes int64 // biggest model that already runs well: on a GPU, or in RAM when no node has a GPU
	for _, e := range catalog {
		if e.Hidden || e.Embedding || e.Decision || e.NeedsBuild != "" {
			continue
		}
		need := needOf(e.ID, e.Bytes, e.Ctx, shapes[e.ID])
		best := fitNo
		var able []advisorNode // the nodes whose llama.cpp can load it
		for _, n := range nodes {
			top := llamaCeiling{n: n.Build}
			if top.lacks(e.MinBuild) || shapes[e.ID] != nil && top.lacks(archBuilds[shapes[e.ID].Arch]) {
				continue
			}
			able = append(able, n)
			if f := fitOnNode(need, n.VRAM, n.RAM); fitRank(f) < fitRank(best) {
				best = f
			}
		}
		if len(able) == 0 && len(nodes) > 0 {
			continue // no node can get a llama.cpp for it: more memory would not help
		}
		if best == fitVRAM || (!anyGPU && best != fitNo) {
			fastBytes = max(fastBytes, e.Bytes)
			continue
		}
		cands = append(cands, cand{e, need, best, able})
	}
	var out []Advice
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].e.Bytes < cands[j].e.Bytes })
	for _, c := range cands {
		if c.e.Bytes <= fastBytes {
			continue
		}
		a := Advice{ID: c.e.ID, Label: c.e.Label, Bytes: c.e.Bytes, Fit: c.fit}
		// cheapest extra RAM that lets it run at all, and cheapest GPU memory that makes it fast
		bestRAM, bestVRAM := int64(-1), int64(-1)
		for _, n := range c.able {
			if c.fit == fitNo {
				var add int64
				if n.VRAM > 0 {
					add = (c.need.Total-n.VRAM*92/100)*100/75 - n.RAM
				} else {
					add = c.need.Total*100/75 - n.RAM
				}
				if add > 0 && (bestRAM < 0 || add < bestRAM) {
					bestRAM, a.Node = add, n.Name
				}
			}
			if n.CanGPU {
				add := (c.need.Total-c.need.RAMOnly)*100/92 - n.VRAM
				if add > 0 && (bestVRAM < 0 || add < bestVRAM) {
					bestVRAM, a.VNode = add, n.Name
					if !n.HasCard {
						a.VNode = n.Name + " (a new card)"
					}
				}
			}
		}
		if c.fit != fitNo {
			a.Node = bestNodeFor(c.need, c.able)
		}
		if bestRAM > 0 {
			a.AddRAM = ceilGB(bestRAM)
		}
		if bestVRAM > 0 {
			a.AddVRAM = ceilGB(bestVRAM)
		}
		a.Text = adviceText(a)
		out = append(out, a)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if out == nil {
		out = []Advice{}
	}
	return out
}

// bestNodeFor names the node that runs a model best today.
func bestNodeFor(need memNeed, nodes []advisorNode) string {
	best, name := fitNo, ""
	for _, n := range nodes {
		if f := fitOnNode(need, n.VRAM, n.RAM); fitRank(f) < fitRank(best) {
			best, name = f, n.Name
		}
	}
	return name
}

func adviceText(a Advice) string {
	var parts []string
	switch a.Fit {
	case fitNo:
		parts = append(parts, "Fits no node today.")
		if a.AddRAM > 0 {
			parts = append(parts, fmt.Sprintf("About %d GB more RAM in %s would let it run, slowly, from memory.", a.AddRAM, a.Node))
		}
	case fitSplit:
		parts = append(parts, fmt.Sprintf("Runs on %s only by spilling from the GPU into RAM, which is slow.", a.Node))
	default:
		parts = append(parts, fmt.Sprintf("Runs on %s from RAM on the CPU, which is slow.", a.Node))
	}
	if a.AddVRAM > 0 {
		parts = append(parts, fmt.Sprintf("About %d GB of GPU memory in %s would run it fully on a GPU.", a.AddVRAM, a.VNode))
	}
	return strings.Join(parts, " ")
}

// advisorNodesLocked reads every node that has reported its hardware. c.mu must be held.
func (c *Controller) advisorNodesLocked() []advisorNode {
	var out []advisorNode
	for _, n := range c.nodes {
		vram, ram, ok := n.loadableMemory()
		if !ok {
			continue
		}
		unified := false
		for _, g := range n.Hello.GPUs {
			if g.Vendor == "apple" {
				unified = true
			}
		}
		// The advice is rough: the reserve is taken off the totals before the usual share is applied.
		vram, ram = max(vram-n.keepFreeVRAM(), 0), max(ram-n.keepFreeRAM(), 0)
		out = append(out, advisorNode{Name: displayName(n), VRAM: vram, RAM: ram, CanGPU: !unified, HasCard: vram > 0, Build: c.llamaCeilingLocked(n).n})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}
