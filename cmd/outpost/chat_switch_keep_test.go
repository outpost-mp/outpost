package main

import (
	"testing"
	"time"
)

// A switch makes room by deleting models from a node. It must leave alone what a person pinned (it may be the only
// copy) and what the node goes back to: the model it was borrowed from and the one its load settings name, each with
// its draft model.
func TestSwitchLeavesKeptModels(t *testing.T) {
	const small, big = "qwen2.5-coder-3b-q4km", "qwen2.5-coder-7b-q4km"
	removed := func(c *Controller) string {
		p, _ := c.planChatLoadWith(needVision, false)
		if p == nil {
			return "no plan"
		}
		out := ""
		for _, r := range p.Removals {
			out += r.Name + " "
		}
		return out
	}
	if got := removed(tightCtl(t)); got != big+" " {
		t.Fatalf("the rig should remove the bigger model, not %q", got)
	}
	loan := func(prev *ModelLoad) *ModelLoad {
		return &ModelLoad{Name: "borrowed", Loan: &TaskLoan{Model: "borrowed", At: time.Now(), Prev: prev}}
	}
	for what, keep := range map[string]func(c *Controller, name string){
		"pinned":                      func(c *Controller, name string) { c.models[name].Pinned, c.models[name].PinnedAt = true, pinnedNow() },
		"set to load":                 func(c *Controller, name string) { c.nodes["n"].LoadPrefs = &ModelLoad{Name: name} },
		"the draft of what is loaded": func(c *Controller, name string) { c.nodes["n"].LoadPrefs = &ModelLoad{Name: "x", Draft: name} },
		"what a borrowed node ran":    func(c *Controller, name string) { c.nodes["n"].LoadPrefs = loan(&ModelLoad{Name: name}) },
		"the draft of what it ran":    func(c *Controller, name string) { c.nodes["n"].LoadPrefs = loan(&ModelLoad{Name: "x", Draft: name}) },
	} {
		c := tightCtl(t)
		keep(c, big)
		if got := removed(c); got != small+" " && got != "no plan" {
			t.Errorf("%s: a switch would remove %q", what, got)
		}
	}
	// With both pinned nothing may go, and the loaded model answers.
	c := tightCtl(t)
	for _, name := range []string{small, big} {
		c.models[name].Pinned, c.models[name].PinnedAt = true, pinnedNow()
	}
	if got := removed(c); got != "no plan" {
		t.Errorf("both pinned: a switch would remove %q", got)
	}
}
