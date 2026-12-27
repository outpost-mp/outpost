package main

// setupTakesModelLocked says whether a model setup on the node means that what it runs now cannot be counted on for
// questions: the node is leaving that model, or loading one. Not so during the pool keeper's own try of a pool that
// failed while another model answers there (poolRestsLocked): the node looks for its helpers first and stops the model
// only when it reaches them, and it reports at once when it does. Counting it out for the whole try sent questions for
// that model to another node, which loaded it over its own model, or refused them when there was no other node; with a
// helper behind a firewall that happened at every retry.
func (c *Controller) setupTakesModelLocked(id string) bool {
	p := c.pipelines[id]
	return p != nil && !(p.auto && c.poolRestsLocked(id))
}
