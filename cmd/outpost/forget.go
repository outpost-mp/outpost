package main

import (
	"context"
	"maps"
	"slices"
	"time"
)

// Job records and deleted items. The controller keeps its newest jobs in memory for the Nodes page (c.jobs): each has a
// label, which can hold a task's title or the start of a picture's prompt, and what the job returned, which for a model
// call is the answer itself. Nothing of that is on disk, but an admin can read it by the job's id until newer jobs push
// it out. So a job is marked with the chat, task, picture or 3D model it worked for, and goes when that is deleted.

type jobItemKey struct{}

// How long a deleted item's id is remembered for jobs that start late, and how many ids at most. No job runs longer
// than a few hours, and past the limit the oldest are let go first, so the list cannot grow without end.
const (
	forgottenFor = 6 * time.Hour
	forgottenMax = 4096
)

// forItem marks the work under ctx as done for one deletable item, by its id.
func forItem(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, jobItemKey{}, id)
}

// itemOf is the item the work under ctx is for: what forItem named, else the task whose build cache it uses.
func itemOf(ctx context.Context) string {
	if id, _ := ctx.Value(jobItemKey{}).(string); id != "" {
		return id
	}
	return cacheScopeOf(ctx)
}

// forgetJobs drops the job records of a deleted item. A job that still runs (it is being cancelled) keeps its record,
// which the node's messages and the waiting caller need, and loses it the moment it ends (finishJobLocked).
func (c *Controller) forgetJobs(item string) {
	if item == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Work for the item that was already past its last check can still send one more job: dispatchJob looks here.
	if c.forgotten == nil {
		c.forgotten = map[string]time.Time{}
	}
	if len(c.forgotten) >= forgottenMax {
		maps.DeleteFunc(c.forgotten, func(_ string, at time.Time) bool { return time.Since(at) > forgottenFor })
	}
	if len(c.forgotten) < forgottenMax {
		c.forgotten[item] = time.Now()
	}
	c.dropJobsLocked(item)
}

// dropJobsLocked drops an item's job records but lets new jobs for it in: for a chat that was emptied, not deleted. c.mu is held.
func (c *Controller) dropJobsLocked(item string) {
	for id, j := range c.jobs {
		if j.item != item {
			continue
		}
		if j.Ended == nil {
			j.dropped = true
			continue
		}
		c.dropJobLocked(id)
	}
}

func (c *Controller) dropJobLocked(id string) {
	if j := c.jobs[id]; j != nil {
		c.dropJobFilesLocked(j, "")
	}
	delete(c.jobs, id)
	if i := slices.Index(c.jobOrder, id); i >= 0 {
		c.jobOrder = slices.Delete(c.jobOrder, i, i+1)
	}
}
