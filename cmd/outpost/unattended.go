package main

// Limits that always apply to unattended runs (a schedule, or a headless saved
// task started by hand, by a webhook or by a "Run saved tasks" token): nobody
// is watching, so commands only run in a sandbox, and a run cannot go on forever.

import (
	"strings"
	"time"
)

// unattendedMaxRun is the longest an unattended task may stay active; after
// that it is stopped, the files written so far are kept and the run is noted.
const unattendedMaxRun = 4 * time.Hour

// execNodesFor is execNodes for work done on behalf of t. For an unattended
// task, nodes whose sandbox is off are left out, whatever the global setting
// says: a command written by a model and run with nobody watching must be
// contained. With no sandboxed node the tests and build are skipped and the
// task log says so, the same as with no exec node at all.
func (c *Controller) execNodesFor(t *Task) []string {
	all := c.execNodes()
	if t == nil {
		return all
	}
	t.mu.Lock()
	unattended, owner := t.Unattended, t.Owner
	t.mu.Unlock()
	return c.filterExecNodes(all, owner, unattended)
}

// execNodesForOwner is execNodes for commands run on behalf of a person (chat
// code runs, 3D renders): the sandbox rule for plain users applies.
func (c *Controller) execNodesForOwner(owner string) []string {
	return c.filterExecNodes(c.execNodes(), owner, false)
}

// filterExecNodes applies the sandbox rules to the exec nodes in all:
//   - unattended work never runs on a node whose sandbox is off;
//   - work for a plain user (not an admin) only runs on a node that confines
//     files (Linux Landlock), unless an admin allowed that node to run
//     everyone's commands without one (NodeRec.OpenExec). Windows and macOS
//     nodes have no file confinement, so they stay admin-only by default.
func (c *Controller) filterExecNodes(all []string, owner string, unattended bool) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	admin := c.ownerIsAdminLocked(owner)
	var out []string
	for _, id := range all {
		n := c.nodes[id]
		if n == nil {
			continue
		}
		if unattended && effectiveSandbox(c.settings.Sandbox, n.Sandbox) == "off" {
			continue
		}
		if !admin && !n.OpenExec && !c.nodeConfinesLocked(n) {
			continue
		}
		out = append(out, id)
	}
	return out
}

// ownerIsAdminLocked: an empty owner (saved before 1.0.0, or no accounts) is the admin.
func (c *Controller) ownerIsAdminLocked(owner string) bool {
	if owner == "" {
		return true
	}
	return c.userByIDLocked(owner).isAdmin()
}

// nodeConfinesLocked reports whether commands on n are confined to their own
// files: the sandbox is on and the node reported a Landlock layer.
func (c *Controller) nodeConfinesLocked(n *NodeRec) bool {
	if effectiveSandbox(c.settings.Sandbox, n.Sandbox) == "off" || n.Hello == nil {
		return false
	}
	for _, l := range n.Hello.SandboxLayers {
		if strings.HasPrefix(l, "landlock") {
			return true
		}
	}
	return false
}

// noExecNote is the log line for "no node can run commands for t": it says
// whether the cause is the sandbox rule for plain users, so the person knows
// to ask an admin.
func (c *Controller) noExecNote(t *Task, what string) string {
	if t != nil {
		t.mu.Lock()
		owner := t.Owner
		t.mu.Unlock()
		if len(c.execNodes()) > 0 {
			c.mu.Lock()
			admin := c.ownerIsAdminLocked(owner)
			c.mu.Unlock()
			if !admin {
				return "No node can run commands safely for this account, so " + what + ". An admin can allow it per node on the Nodes page."
			}
		}
	}
	if _, pooled := c.execNodesSplit(); len(pooled) > 0 {
		return "No node can run commands now, so " + what + ". Nodes that pool memory or run the picture server do not run commands unless their sandbox is strict."
	}
	return "No node has exec enabled, so " + what + "."
}

// stopOverlongUnattended stops unattended tasks that have been active for more
// than unattendedMaxRun. It runs from the schedule loop.
func (c *Controller) stopOverlongUnattended(now time.Time) {
	c.mu.Lock()
	var list []*Task
	for _, t := range c.tasks {
		list = append(list, t)
	}
	c.mu.Unlock()
	for _, t := range list {
		t.mu.Lock()
		// Count the current run (a follow-up, resume or re-run starts a new
		// one), not the task's age.
		started := t.runStarted
		if started.IsZero() {
			started = t.Created
		}
		over := t.Unattended && now.Sub(started) > unattendedMaxRun
		cancel := t.cancel
		t.mu.Unlock()
		if !over || !taskActive(t) {
			continue
		}
		if cancel != nil {
			cancel()
		}
		t.setStatus("failed")
		t.logf("warn", "Stopped: an unattended task may run for at most %s. Files written so far are kept.", unattendedMaxRun)
	}
}
