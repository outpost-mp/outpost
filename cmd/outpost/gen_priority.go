package main

// Priority between coding tasks and picture work on the same cluster.
//   - A node that is rendering a picture or clip is not handed coding calls
//     (the renderer and llama-server would fight over its memory). While it
//     still downloads the image model, which can take hours, it is.
//   - Settings → Images can also hold back all new picture work while any
//     coding task is working, so a long video render cannot starve a task.
// Pictures already rendering are never interrupted.

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// nodeMakingPicture says whether the node is rendering now, or about to. c.mu may be held;
// the picture lock is always taken after it (as dispatchGens does).
func (c *Controller) nodeMakingPicture(id string) bool {
	if c.gens == nil {
		return false
	}
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	return c.gens.busy[id] && !c.gens.readying[id]
}

// pictureComing says whether the node has a picture to make, also while it is still made ready for it. No model is
// loaded there by itself then: it would be in the way as soon as the picture begins.
func (c *Controller) pictureComing(id string) bool {
	if c.gens == nil {
		return false
	}
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	return c.gens.busy[id]
}

// setReadying notes that a node is being made ready for its picture, or that it is ready.
func (s *genStore) setReadying(id string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !on {
		delete(s.readying, id)
		return
	}
	if s.readying == nil {
		s.readying = map[string]bool{}
	}
	s.readying[id] = true
}

// genAnswerWait is how long a picture waits for the answers a node still writes; a coding subtask holds its node to its end.
const genAnswerWait = 30 * time.Minute

// genAnswersEnd waits for the answers and model loads that began while the node was made ready: it gets no new ones now,
// and it would refuse the picture for them. After genAnswerWait the node is asked all the same.
func (c *Controller) genAnswersEnd(ctx context.Context, id string) error {
	for end := time.Now().Add(genAnswerWait); time.Now().Before(end); {
		c.mu.Lock()
		answering := c.peekLiveLocked(id).conn != nil && (c.peekLiveLocked(id).reserved > 0 || c.pipelines[id] != nil || c.claimedLocked(id))
		c.mu.Unlock()
		if !answering {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

// anyTaskWorking says whether a coding task is planning, writing, testing or
// fixing. It must not be called with c.mu held: task locks are taken one by
// one after the list is copied.
func (c *Controller) anyTaskWorking() bool {
	c.mu.Lock()
	list := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		list = append(list, t)
	}
	c.mu.Unlock()
	for _, t := range list {
		t.mu.Lock()
		working := t.workingLocked()
		t.mu.Unlock()
		if working {
			return true
		}
	}
	return false
}

// matches says whether a request's prompt, model, label, source or one of its
// seeds contains q (case-insensitive).
func (g *GenRec) matches(q string) bool {
	q = strings.ToLower(q)
	for _, f := range []string{g.Prompt, g.Negative, g.Model, g.Label, g.Source} {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	for _, it := range g.Items {
		if strconv.FormatInt(it.Seed, 10) == q {
			return true
		}
	}
	return false
}
