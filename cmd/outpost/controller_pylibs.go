package main

// Controller side of the Excel and Word packages for Run code (node_pylibs.go): which nodes have them, and
// getting uv onto a node that needs it to fetch them.

import (
	"context"
	"log"
	"sync"
	"time"
)

var pyLibsUV = struct {
	mu    sync.Mutex
	tried map[string]time.Time // node id -> when a uv install was last started for it
}{tried: map[string]time.Time{}}

// pyLibsFirstOnly returns the nodes among ids whose Python has the packages.
func (c *Controller) pyLibsFirstOnly(ids []string) []string {
	var have []string
	for _, id := range ids {
		if tools, known := c.nodeTools(id); known && hasTool(tools, pyLibsToolName) {
			have = append(have, id)
		}
	}
	return have
}

// pyLibsFirst narrows a Python run to the nodes that have the packages when some do, so a model told it
// can import openpyxl is not sent to a node without it. Nodes without them that also lack uv get uv in the
// background (a node fetches the packages itself once uv is there and a Python job arrives).
func (c *Controller) pyLibsFirst(ids []string) []string {
	have := c.pyLibsFirstOnly(ids)
	for _, id := range ids {
		tools, known := c.nodeTools(id)
		if !known || hasTool(tools, pyLibsToolName) || hasTool(tools, "uv") || len(c.confinedNodes([]string{id})) == 0 {
			continue // only a node whose sandbox confines files shares the packages between jobs
		}
		pyLibsUV.mu.Lock()
		last := pyLibsUV.tried[id]
		again := last.IsZero() || time.Since(last) > pyLibsRetryWait
		if again {
			pyLibsUV.tried[id] = time.Now()
		}
		pyLibsUV.mu.Unlock()
		if !again {
			continue
		}
		go func(id string) {
			ctx, cancel := context.WithTimeout(context.Background(), autoToolWait)
			defer cancel()
			if err := c.installToolchainOn(ctx, id, "uv", false); err != nil {
				log.Printf("uv was not installed on %s for the Excel and Word packages: %v", c.nodeLabel(id), explainErr(err))
			}
		}(id)
	}
	if len(have) > 0 {
		return have
	}
	return ids
}
