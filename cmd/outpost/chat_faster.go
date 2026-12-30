package main

// Which node answers a chat on Auto when one of them is much slower than another. A model that suits a message best,
// or the node that has the chat in its prompt cache, is worth something, but not minutes: on the lab a project chat got
// all its answers from a node without a graphics card at 7 tokens a second, the first after almost six minutes, while
// another node answered at 51. So a slow node gives way to a much faster one that is free. It still answers while the
// faster one is busy.

import "slices"

const (
	chatSlowGenTPS   = 20  // tokens a second written; a node at this speed or more never gives way
	chatMuchFaster   = 3   // times the speed of the slow node, so alike nodes never trade a chat
	chatTypicalOut   = 600 // tokens in an answer, to weigh time saved against reading the chat again
	chatRereadWorth  = 2   // answers' worth of saved time that reading the chat again may cost
	chatReadPerWrite = 4   // prompt reading speed for each token a second written, when it was not measured
)

// fasterNodes lists the nodes among ids that should answer this message rather than node slow. aff is where the chat
// was last answered: the prompt that node still holds counts for it. It is empty when slow is not slow, or nothing is
// known about its speed.
func (c *Controller) fasterNodes(need, slow string, aff chatAff, ids []string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	model, gen := c.speedLocked(slow)
	lost := c.lostGPULocked(slow) // its measured speed may be the lost card's
	if model == "" || !lost && (gen <= 0 || gen >= chatSlowGenTPS) {
		return nil
	}
	if need == "" {
		need = needGeneral
	}
	cfg := c.roleCfgLocked(needRole(need))
	chosen := func(m string) bool { return cfg.Model == m || slices.Contains(cfg.Fallbacks, m) }
	tier := c.modelTierLocked(model, c.loadedModelBytesLocked(slow))
	var out []string
	for _, id := range ids {
		m, fast := c.speedLocked(id)
		if id == slow || fast <= 0 || c.lostGPULocked(id) || !lost && fast < chatMuchFaster*gen {
			continue
		}
		if _, col, _ := c.healthOf(id); col == "red" {
			continue // unreliable this week (node_health.go)
		}
		// Never for a weaker model, one that cannot do the work, or over a model a person chose for this kind of message.
		if c.modelTierLocked(m, c.loadedModelBytesLocked(id)) < tier || !c.modelMayServeLocked(need, m) ||
			need != needGeneral && chosen(model) && !chosen(m) {
			continue
		}
		if aff.node == slow && aff.model == model {
			was := gen
			if lost {
				was = fast / chatMuchFaster
			}
			saved := chatTypicalOut/was - chatTypicalOut/fast
			if float64(aff.prompt)/c.readSpeedLocked(id, m, fast) > chatRereadWorth*saved {
				continue
			}
		}
		out = append(out, id)
	}
	return out
}

// readSpeedLocked is how fast a node reads a prompt with its model, in tokens a second.
func (c *Controller) readSpeedLocked(id, model string, gen float64) float64 {
	if n := c.nodes[id]; n != nil {
		if v := n.ReadTPS[model]; v > 0 {
			return v
		}
		if n.Bench != nil && n.Bench.Model == model && n.Bench.PromptTPS > 0 {
			return n.Bench.PromptTPS
		}
	}
	return chatReadPerWrite * gen
}

// givesWay says whether a much faster node than id is free now, among those that pass want.
func (c *Controller) givesWay(need, id string, aff chatAff, want func(string) bool) bool {
	ids := c.workerNodes()
	if want != nil {
		ids = slices.DeleteFunc(ids, func(o string) bool { return !want(o) })
	}
	return slices.ContainsFunc(c.fasterNodes(need, id, aff, ids), func(o string) bool { return !c.isReserved(o) })
}

// fastFirst moves the nodes that a much faster one in ids stands for to the end, and keeps the order otherwise. A call
// tries them in that order, so a slow node answers only when the faster ones are taken.
func (c *Controller) fastFirst(need string, aff chatAff, ids []string) []string {
	var first, last []string
	for _, id := range ids {
		if len(c.fasterNodes(need, id, aff, ids)) > 0 {
			last = append(last, id)
		} else {
			first = append(first, id)
		}
	}
	return append(first, last...)
}
