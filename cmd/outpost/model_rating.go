package main

// The rating the Models page shows as five bars: how well a model runs on one node, from how it fits and
// the speed expected there (best_fit.go). 5 fits in graphics memory or is at least speedFast; 4 is
// speedGood or more; 3 speedUsable or more; 2 at least half of that; 1 slower; 0 does not fit.
// A speed this node was benchmarked at with this very model counts before the fit.

const speedFast = 20.0 // tok/s: replies arrive about as fast as they are read

func speedRating(tps float64) int {
	switch {
	case tps >= speedFast:
		return 5
	case tps >= speedGood:
		return 4
	case tps >= speedUsable:
		return 3
	case tps >= speedUsable/2:
		return 2
	}
	return 1
}

// rateFitsLocked fills Rating and TPS in fits, the estimates for one model. name is "" for a file that is
// not in the library or catalog yet. It returns fits. c.mu must be held.
func (c *Controller) rateFitsLocked(fits []NodeFit, name string, bytes int64, ctx int, shape *ModelShape) []NodeFit {
	c.noteBuildsLocked(fits, name)
	for i := range fits {
		f := &fits[i]
		n := c.nodes[f.NodeID]
		if f.Fit == fitNo || n == nil || n.Hello == nil {
			continue
		}
		if b := n.Bench; b != nil && name != "" && b.Model == name && max(b.GenTPS, b.TokPerSec) > 0 {
			f.TPS = b.GenTPS
			if f.TPS <= 0 {
				f.TPS = b.TokPerSec
			}
			f.Rating = speedRating(f.TPS)
			continue
		}
		if f.Fit == fitVRAM {
			f.Rating = 5
			continue
		}
		need := needOf(name, bytes, ctx, shape).on(n.Hello)
		o := LoadOption{Name: name, Bytes: bytes, shape: shape, Fit: f.Fit, Need: need.Total, ramOnly: need.RAMOnly}
		vram, ram, _ := n.loadableMemory()
		uv, _ := n.usableMemory(vram, ram)
		var benchCost *modelCost
		if n.Bench != nil {
			if m := c.models[n.Bench.Model]; m != nil {
				mc := costOf(m.BytesTotal, pickShape(m.Shape, c.catShapes[m.Name]))
				benchCost = &mc
			} else if e := catalogEntry(n.Bench.Model); e != nil {
				mc := costOf(e.Bytes, c.catShapes[e.ID])
				benchCost = &mc
			}
		}
		n.estimateSpeed(&o, uv, isAppleSilicon(n.Hello) && vram == 0, benchCost)
		if o.EstTPS <= 0 {
			continue
		}
		f.TPS, f.Rating = o.EstTPS, speedRating(o.EstTPS)
	}
	return fits
}
