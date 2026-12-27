package main

import (
	"context"
	"log"
	"slices"
	"time"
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
	if p != nil && p.release {
		p = nil // a file is copied to the node, which can take hours: what it runs goes on answering
	}
	switch {
	case p == nil && !c.stillLoadingLocked(id):
		return false
	case hb == nil || !hb.InferenceRdy:
		return true
	case p == nil: // a load from before this controller started: questions sent there could keep it from starting
		return !c.ownModelAnswersLocked(id)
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

// How long a person's pooled load goes on asking a node that is still answering, and the pause between two tries (the
// node itself waits answerPatience each time). Variables so that tests need not wait.
var (
	pastAnswersFor   = 10 * time.Minute
	pastAnswersPause = time.Second
)

// refusedForAnswersLocked: the node reports how a load ended, and this says whether that is only a pause in a person's
// pooled load. A node starts a load only at a moment when it answers nothing (errAnswering). As questions still go there
// while a person's pool is set up, there may be no such moment, or a long answer began meanwhile. The person's Load must
// win: from now on the node gets no new questions, and loadPastAnswers tells it to load again. It is decided here,
// where the report comes in, so that such a pause is not noted and notified as a failed load. Not when no question
// could go there during the setup: then the load is refused as it always was. c.mu must be held.
func (c *Controller) refusedForAnswersLocked(id string, st OpStatus) bool {
	p, n := c.pipelines[id], c.nodes[id]
	// The whole error, as the node says it: the controller's own note of the failure that ends the setup has more words.
	if st.Op != "model.load" || st.State != "failed" || st.Error != errAnswering.Error() ||
		p == nil || !p.byHand || n == nil || len(n.Pool) == 0 || n.LoadPrefs == nil || n.LoadPrefs.Name != st.Target {
		return false
	}
	if !p.alone {
		if !c.ownModelAnswersLocked(id) {
			return false
		}
		p.alone, p.until = true, time.Now().Add(pastAnswersFor)
	}
	p.again = time.Now().Before(p.until)
	return p.again
}

// loadPastAnswers has the node load again for as long as its refusal is only a pause (refusedForAnswersLocked). err is
// how the load ended that was sent last.
func (c *Controller) loadPastAnswers(ctx context.Context, id string, ml ModelLoad, err error) error {
	for err != nil {
		c.mu.Lock()
		p := c.pipelines[id]
		again := ctx.Err() == nil && p != nil && p.again // a setup that was replaced is cancelled, so p is this one's
		if again {
			p.again = false
		}
		c.mu.Unlock()
		if !again {
			return err
		}
		log.Printf("node %s: %s waits for the node to finish answering; it gets no new questions until then", id, ml.Name)
		c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "loading"}) // also so that a failure from here on is noted as one
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pastAnswersPause):
		}
		err = c.loadOnce(ctx, id, ml)
	}
	return nil
}
