package main

// A picture waits for a busy node rather than going to one that does the job much worse: a node without the model
// downloads gigabytes and unloads its chat model for it, and one that has to use its processor takes minutes for what a
// graphics card does in seconds.

import "time"

// genWaitFor is how long pictures wait for a busy node before they go to such another one. It starts again with each
// picture the node begins, so a long queue that moves on stays together. A getting-ready elsewhere takes about as long.
var genWaitFor = 5 * time.Minute

// genRestartFor is how long a node that went offline counts as one that is only restarting.
const genRestartFor = 2 * time.Minute

// waitLocked says whether a picture should wait although node free (nil: there is none) could take it: a node that has
// the model and is better placed is busy or restarting, and not for longer than genWaitFor yet. It notes the nodes waited for in
// held. gens.mu must be held.
func (g *genStore) waitLocked(nodes []GenNode, free *GenNode, held map[string]bool, now time.Time) bool {
	wait := false
	for i := range nodes {
		n := &nodes[i]
		if !(n.CanRun && n.brief || n.restarts) || !n.HasModel || free != nil && free.HasModel && fitRank(free.Fit) <= fitRank(n.Fit) {
			continue
		}
		held[n.ID] = true
		since, ok := g.waits[n.ID]
		if !ok {
			if g.waits == nil {
				g.waits = map[string]time.Time{}
			}
			since = now
			g.waits[n.ID] = now
		}
		wait = wait || now.Sub(since) < genWaitFor
	}
	return wait
}
