package main

import (
	"testing"
	"time"
)

// Outpost puts a model for a role that is always ready only on a node that is connected, empty and left alone by
// everybody else: each of these alone keeps it away.
func TestANodeIsFilledOnlyWhenNobodyElseHasIt(t *testing.T) {
	model := "qwen2.5-coder-3b-q4km"
	yes, no := true, false
	other := time.Now().Add(12 * time.Hour)
	for _, tc := range []struct {
		name string
		do   func(c *Controller, n *NodeRec, hb *Heartbeat)
		want bool
	}{
		{"nothing in the way", func(c *Controller, n *NodeRec, hb *Heartbeat) {}, true},
		{"asked to share it", func(c *Controller, n *NodeRec, hb *Heartbeat) { n.ChatSwitch = &yes }, true},
		{"its models are chosen by hand", func(c *Controller, n *NodeRec, hb *Heartbeat) { n.ChatSwitch = &no }, false},
		{"away", func(c *Controller, n *NodeRec, hb *Heartbeat) { c.lives["n"].conn = nil }, false},
		{"not reported yet", func(c *Controller, n *NodeRec, hb *Heartbeat) { c.lives["n"].hb = nil }, false},
		{"never said what it is", func(c *Controller, n *NodeRec, hb *Heartbeat) { n.Hello = nil }, false},
		{"runs a model", func(c *Controller, n *NodeRec, hb *Heartbeat) { hb.LoadedModel = "something" }, false},
		{"paused", func(c *Controller, n *NodeRec, hb *Heartbeat) { hb.Paused = true }, false},
		{"its card is lent out", func(c *Controller, n *NodeRec, hb *Heartbeat) { hb.GPUYielding = true }, false},
		{"a load is under way", func(c *Controller, n *NodeRec, hb *Heartbeat) { c.pipelines["n"] = newPipeline(func() {}) }, false},
		{"a call is running", func(c *Controller, n *NodeRec, hb *Heartbeat) { c.lives["n"].reserved = 1 }, false},
		{"claimed for a chat", func(c *Controller, n *NodeRec, hb *Heartbeat) { c.lives["n"].placing = &placing{} }, false},
		{"has helpers of its own", func(c *Controller, n *NodeRec, hb *Heartbeat) { n.Pool = []string{"m"} }, false},
		{"helps another node", func(c *Controller, n *NodeRec, hb *Heartbeat) { c.nodes["m"] = &NodeRec{ID: "m", Pool: []string{"n"}} }, false},
		{"outside its hours", func(c *Controller, n *NodeRec, hb *Heartbeat) {
			n.Hours = &WorkHours{From: other.Format("15:04"), To: other.Add(time.Hour).Format("15:04")}
		}, false},
	} {
		c := switchCtl(bigCPU(), "")
		setConns(c, map[string]*nodeConn{"n": {}})
		c.settings.Placement, c.settings.PlacementAutoGB = "", 1000
		c.dataDir = t.TempDir()
		if c.pipelines == nil {
			c.pipelines = map[string]*pipeline{}
		}
		libModel(c, model, true)
		tc.do(c, c.nodes["n"], c.lives["n"].hb)
		p, _ := c.planEmptyNode("", model, false)
		if (p != nil) != tc.want || p != nil && (p.Node != "n" || p.Model != model) {
			t.Errorf("%s: %+v", tc.name, p)
		}
	}
}
