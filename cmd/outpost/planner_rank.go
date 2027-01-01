package main

// Which loaded model plans under Auto. A bigger model usually plans better, but not always: an 80B coder that writes good
// code planned worse than a 35B that thinks. What was measured goes before size.

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// measuredPlanner is a model that planned whole graded tasks (testing/task_grade): right of done.
type measuredPlanner struct {
	base        string // the start of its name, up to the size
	right, done int
	// weight times its file size is where it stands among all models. The measured ones share out their own sizes by
	// result, so the best of them stands where the biggest would and a bigger model nobody measured still goes first.
	weight float64
}

// Best first. Figures and how to add one: docs/roadmap/auto-planner-by-results.md.
var measuredPlanners = []measuredPlanner{
	{"qwen4-35b-a3b", 11, 15, 1.4},
	{"qwen3.6-35b-a3b", 16, 27, 1},
	{"qwen3-coder-next", 11, 30, 0.43},
}

// plannerQuantRe is what may follow the base name: a build or a file format, not another maker's version of the model.
var plannerQuantRe = regexp.MustCompile(`^(-80b-a3b)?(-instruct)?(-gguf)?(-ud)?(-(i?q\d\w*|mxfp\d\w*|b?f(16|32)|fp\d+|awq|gptq|int\d))?(-gguf|\.gguf)?$`)

// measuredAs is the measured model that name is a build of, nil when nobody measured it.
func measuredAs(name string) *measuredPlanner {
	name = strings.ToLower(name)
	name = name[strings.LastIndexByte(name, '/')+1:]
	for i := range measuredPlanners {
		if rest, ok := strings.CutPrefix(name, measuredPlanners[i].base); ok && plannerQuantRe.MatchString(rest) {
			return &measuredPlanners[i]
		}
	}
	return nil
}

// plannerWeight says how well a model should plan, higher is better: its size, corrected where it was measured.
func plannerWeight(name string, bytes int64) float64 {
	if m := measuredAs(name); m != nil {
		return float64(bytes) * m.weight
	}
	return float64(bytes)
}

// bestPlannersFirst sorts nodes that can work (workerNodes order) by how well their models plan. Nodes that were unreliable
// this week stay behind the others.
func (c *Controller) bestPlannersFirst(ids []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	weight, red := map[string]float64{}, map[string]int{}
	for _, id := range ids {
		if hb := c.peekLiveLocked(id).hb; hb != nil {
			weight[id] = plannerWeight(hb.LoadedModel, c.loadedModelBytesLocked(id))
		}
		if score, color, _ := c.healthOf(id); score > 0 && color == "red" {
			red[id] = 1
		}
	}
	slices.SortStableFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(red[a], red[b]), cmp.Compare(weight[b], weight[a]))
	})
	return ids
}
