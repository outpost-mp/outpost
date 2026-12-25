package main

// The controller's side of a laptop that rests on battery or when very hot (node_rest.go).

// resting says whether a node takes no work because of its battery or its heat.
func (hb *Heartbeat) resting() bool {
	return hb != nil && hb.Paused && (hb.PausedBy == restBattery || hb.PausedBy == restHeat)
}

// pausedText is why a paused node takes no work.
func pausedText(hb *Heartbeat) string {
	switch {
	case !hb.resting():
		return "the node is paused"
	case hb.PausedBy == restBattery:
		return "the node runs on battery and takes no new work"
	}
	return "the node is very hot and takes no new work"
}

// noteRestLocked writes into the node's history that it began or stopped resting. A bypass was asked for in the web UI,
// which writes its own line, or at the machine. c.mu must be held.
func (c *Controller) noteRestLocked(id string, old, hb *Heartbeat) {
	if old == nil && hb.resting() || old != nil && hb.resting() && old.PausedBy != hb.PausedBy {
		what := "Paused: on battery"
		if hb.PausedBy == restHeat {
			what = "Paused: very hot"
		}
		c.recordNodeEvent(id, "pause", what, "")
		return
	}
	if b := hb.Battery; old.resting() && !hb.Paused && (b == nil || !b.Bypass) {
		what := "Takes work again" // its setting was changed
		switch {
		case old.PausedBy == restBattery && (b == nil || !b.OnBattery):
			what = "Plugged in, takes work again"
		case old.PausedBy == restHeat && (b == nil || !b.Hot):
			what = "Cooled down, takes work again"
		}
		c.recordNodeEvent(id, "resume", what, "")
	}
}
