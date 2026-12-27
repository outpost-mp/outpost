package main

import (
	"context"
	"log"
	"slices"
	"strings"
)

// setupTakesModelLocked says whether a model setup on the node means that what it runs now cannot be counted on for
// questions: the node is leaving that model, or loading one. Not so while a pool is set up there and another model
// answers: the node looks for its helpers first and stops the model only when it reaches them, and it reports at once
// when it does. Counting it out for the whole setup sent questions for that model to another node, which loaded it over
// its own model, or refused them when there was no other node. That holds for the pool keeper's own try of a pool that
// failed (poolRestsLocked), which a helper behind a firewall repeats at every retry, and for a person's Load
// (ownModelAnswersLocked), unless the questions kept it from starting (loadPastAnswers). Only while that model is ready:
// one that is still starting (the model the node goes back to after the try, say) is no reason to make a question wait.
// c.mu must be held.
func (c *Controller) setupTakesModelLocked(id string) bool {
	p, hb := c.pipelines[id], c.peekLiveLocked(id).hb
	switch {
	case p == nil:
		return false
	case hb == nil || !hb.InferenceRdy:
		return true
	case p.auto:
		return !c.poolRestsLocked(id)
	case p.byHand:
		return p.alone || !c.ownModelAnswersLocked(id)
	}
	return true
}

// ownModelAnswersLocked: the node is to run a pool, and what it reports runs without helpers. A model that has helpers
// does not count: setting up the next pool takes them away or has them lend anew, which ends it. Nor does a node too old
// to say so (featSaysPooled), which may also be too old to look for its helpers before it stops its model. c.mu must be held.
func (c *Controller) ownModelAnswersLocked(id string) bool {
	n, hb := c.nodes[id], c.peekLiveLocked(id).hb
	return n != nil && len(n.Pool) > 0 && hb != nil && hb.LoadedModel != "" && !hb.LoadedPooled &&
		n.Hello != nil && slices.Contains(n.Hello.Features, featSaysPooled)
}

// loadPastAnswers is for a person's pooled load that ended with err. A node starts a load only at a moment when it answers
// nothing (errAnswering), and as questions still go there while it looks for its helpers, there may be no such moment.
// The person's Load must win: from now on the node gets no new questions, and it is told to load once more.
func (c *Controller) loadPastAnswers(ctx context.Context, id string, ml ModelLoad, err error) error {
	if err == nil || !ml.pooled() || !strings.Contains(err.Error(), errAnswering.Error()) {
		return err
	}
	c.mu.Lock()
	p := c.pipelines[id]
	again := ctx.Err() == nil && p != nil && p.byHand && !p.alone && c.ownModelAnswersLocked(id) // else no new question went there anyway
	if again {
		p.alone = true
	}
	c.mu.Unlock()
	if !again {
		return err
	}
	log.Printf("node %s: %s did not load because the node was answering; it gets no new questions now, and is told once more", id, ml.Name)
	return c.loadAgain(ctx, id, ml)
}
