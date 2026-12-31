package main

// Sleep when idle, controller side. A node with the setting on (off by
// default) asks to suspend its machine once it has been idle long enough
// (node_sleep.go). The controller agrees only when it has nothing for the node,
// and in the same locked step stops sending it work, so no call can land on a
// machine that is on its way down. A sleeping node is woken with Wake-on-LAN
// (wol.go) by the first request that needs it: a chat or API call for the node
// or its model, the "started typing" warm-up, a task with no worker, or the
// Wake button.

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const (
	minSleepAfter = 5 * time.Minute  // shorter waits would suspend a machine between two steps of the same piece of work
	wakeResend    = 20 * time.Second // the packet is plain UDP and can be lost: send it again while something waits
	opStaleAfter  = 15 * time.Minute // an unfinished node operation older than this no longer holds sleep back
)

// Timings, shortened by tests.
var (
	wakeGrace       = 3 * time.Minute  // a woken node that has not connected by then "did not wake"
	sleepCloseAfter = 60 * time.Second // the controller closes a sleeping node's connection itself if the node has not
)

// parseSleepAfter reads the setting: empty, 0, never and off mean never (0).
func parseSleepAfter(s string) (time.Duration, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	d, err := parseIdleDuration(s)
	if err != nil {
		return 0, err
	}
	if d > 0 && d < minSleepAfter {
		return 0, fmt.Errorf("%q is too short; the least is 5m (or empty for never)", strings.TrimSpace(s))
	}
	return d, nil
}

// sleepAfterOf is the node's idle time before it may sleep; 0 = never. The
// built-in node shares the controller's machine and never sleeps.
func sleepAfterOf(n *NodeRec) time.Duration {
	if n == nil || n.Local {
		return 0
	}
	d, err := parseSleepAfter(n.SleepAfter)
	if err != nil {
		return 0
	}
	return d
}

// asleepLocked reports a node that is asleep on purpose and has not failed a wake.
func (c *Controller) asleepLocked(id string) bool {
	n := c.nodes[id]
	return n != nil && n.AsleepSince != nil && !n.WakeFailed && c.peekLiveLocked(id).conn == nil
}

// sleepRefusalLocked is why the node may not sleep right now ("" = it may).
func (c *Controller) sleepRefusalLocked(n *NodeRec, now time.Time) string {
	id := n.ID
	hb := c.peekLiveLocked(id).hb
	switch {
	case n.Local:
		return "the built-in node shares the controller's machine"
	case sleepAfterOf(n) == 0:
		return "sleep when idle is off for this node"
	case n.Hello == nil || len(n.Hello.MACs) == 0:
		return "the node has not reported a network card to wake it by"
	case c.runningLocked(id) > 0:
		return "a job is running on it"
	case c.peekLiveLocked(id).reserved > 0:
		return "a call is holding it"
	case n.Benching:
		return "a speed test is running"
	case len(n.Pool) > 0 || c.lendingToLocked(id) != "" || (hb != nil && hb.RPCEndpoint != ""):
		return "it is part of a memory pool"
	case c.setupOnLocked(id) || c.claimedLocked(id) || c.peekLiveLocked(id).loanBack != nil:
		return "a model is being set up on it"
	case c.onlyExecNodeLocked(id):
		return "it is the only node that runs commands"
	case c.rollout.running() || c.everything.running():
		return "an update run is in progress"
	}
	if !c.peekLiveLocked(id).restarts.IsZero() {
		return "a restart is in progress"
	}
	if u := c.peekLiveLocked(id).update; u != nil && u.State != "done" && u.State != "failed" && now.Sub(u.Updated) < opStaleAfter {
		return "an update is in progress"
	}
	if t := c.peekLiveLocked(id).tune; t != nil && t.Ended == nil {
		return "a tuning run is in progress"
	}
	for other, lv := range c.lives {
		op := lv.op
		if op == nil {
			continue
		}
		if op == nil || finalOpState(op.State) || now.Sub(op.Updated) > opStaleAfter {
			continue
		}
		if other == id {
			return "an operation is in progress on it (" + op.Op + ")"
		}
	}
	for _, lv := range c.lives {
		sources := lv.peerCopies // set by copyFromPeers for as long as the copy runs
		for _, src := range sources {
			if src == id {
				return "another node is copying a model from this node"
			}
		}
	}
	if role := c.onlyAlwaysReadyLocked(id); role != "" {
		return "it is the only node with a model for the " + role + " role, which is set to Always ready"
	}
	return ""
}

// onlyAlwaysReadyLocked names a role marked "Always ready" that this node's
// model fills and no other connected node's does ("" = none). Such a node
// stays awake: that is what Always ready asks for.
func (c *Controller) onlyAlwaysReadyLocked(id string) string {
	now := time.Now()
	fills := func(node string, cfg RoleCfg, need string) bool {
		hb := c.peekLiveLocked(node).hb
		if c.peekLiveLocked(node).conn == nil || hb == nil || hb.LoadedModel == "" {
			return false
		}
		// Another node that answers nobody now (paused, its card given to a game, outside its hours) does not count, as in onlyExecNodeLocked.
		if n := c.nodes[node]; node != id && (n == nil || hb.Paused || hb.GPUYielding || !n.Hours.open(now)) {
			return false
		}
		ok, _ := c.roleServesLocked(cfg, need, hb.LoadedModel) // a loaded fallback fills the role too
		return ok && !(need == needVision && c.noPicturesLocked(node, hb.LoadedModel))
	}
	for _, cfg := range roleLineup(c.settings.Roles) {
		need := roleNeed(cfg.Role)
		if cfg.Keep != "always" || need == "" || !fills(id, cfg, need) {
			continue
		}
		others := false
		for other, lv := range c.lives {
			if lv.conn == nil {
				continue
			}
			if other != id && fills(other, cfg, need) {
				others = true
				break
			}
		}
		if !others {
			return cfg.Role
		}
	}
	return ""
}

// onlyExecNodeLocked reports a node with commands on while no other connected
// node has them on. Nothing wakes a sleeping node because a command needs one
// (a task's tests, Run code in a chat, a 3D render all look at connected nodes
// only), so the last such node stays awake.
func (c *Controller) onlyExecNodeLocked(id string) bool {
	n := c.nodes[id]
	if n == nil || !n.ExecEnabled {
		return false
	}
	now := time.Now()
	for other, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		o := c.nodes[other]
		if other == id || o == nil || !o.ExecEnabled {
			continue
		}
		// A paused node, or one outside its hours, takes no commands (execNodesSplit): it does not count.
		if hb := c.peekLiveLocked(other).hb; (hb != nil && hb.Paused) || !o.Hours.open(now) {
			continue
		}
		return false
	}
	return true
}

// sleepRequestLocked answers a node that asks to sleep. On yes the node is
// marked asleep and taken offline (its record's conn cleared) before c.mu is released, so nothing
// can be dispatched to it between the check and its suspend; its socket stays
// open a little longer only so the answer (and the node's last heartbeat)
// can pass.
func (c *Controller) sleepRequestLocked(id string, nc *nodeConn, now time.Time) {
	n := c.nodes[id]
	if n == nil || nc == nil || c.peekLiveLocked(id).conn != nc {
		return
	}
	if why := c.sleepRefusalLocked(n, now); why != "" {
		go nc.send("node.sleep_no", SleepAnswer{Reason: why})
		return
	}
	n.AsleepSince, n.WakeFailed = &now, false
	c.recordNodeEvent(id, "sleep", "Went to sleep (idle)", "")
	c.peekLiveLocked(id).conn = nil
	c.peekLiveLocked(id).woken = time.Time{}
	c.peekLiveLocked(id).wakeTry = time.Time{}
	n.LastSeenAt = &now
	c.saveNodesLocked()
	log.Printf("node %s (%s) is idle and going to sleep; it is woken with Wake-on-LAN when it is needed", id, displayName(n))
	wait := sleepCloseAfter
	go func() {
		_ = nc.send("node.sleep_ok", struct{}{})
		// The node closes the connection before it suspends. If it has not
		// (it hung, or changed its mind without reconnecting), close it here so
		// the node connects afresh and is shown as awake again.
		time.Sleep(wait)
		if nc.conn != nil {
			nc.conn.Close(websocket.StatusGoingAway, "asleep")
		}
	}()
}

// nodeAwakeLocked clears the sleep marks of a node that has just connected.
// The caller saves nodes.json.
func (c *Controller) nodeAwakeLocked(n *NodeRec, now time.Time) {
	if n.AsleepSince != nil {
		c.recordNodeEvent(n.ID, "wake", "Awake again", "")
		log.Printf("node %s (%s) is awake again after %s asleep", n.ID, displayName(n), now.Sub(*n.AsleepSince).Round(time.Second))
	}
	n.AsleepSince, n.WakeFailed = nil, false
	c.peekLiveLocked(n.ID).wakeTry = time.Time{}
}

// wakeTryLocked notes that a wake packet went to a sleeping node, starting the
// wait that sweepSleepLocked ends. A manual Wake (fresh) gives a node that failed
// before a fresh try.
func (c *Controller) wakeTryLocked(id string, now time.Time, fresh bool) {
	n := c.nodes[id]
	if n == nil || n.AsleepSince == nil || c.peekLiveLocked(id).conn != nil {
		return
	}
	again := fresh && n.WakeFailed // also while a waiting task's own try is open
	if again || c.peekLiveLocked(id).wakeTry.IsZero() {
		c.liveLocked(id).wakeTry = now
	}
	if again {
		n.WakeFailed = false
		c.saveNodesLocked()
	}
}

// sweepSleepLocked, from the offline sweeper: a sleeping node that was sent a
// wake packet and has not connected within wakeGrace is marked "did not wake"
// and reported once, in place of the plain offline notification.
func (c *Controller) sweepSleepLocked(now time.Time) {
	for id, lv := range c.lives {
		start := lv.wakeTry
		if start.IsZero() {
			continue
		}
		n := c.nodes[id]
		if n == nil || c.peekLiveLocked(id).conn != nil || n.AsleepSince == nil {
			lv.wakeTry = time.Time{}
			continue
		}
		if now.Sub(start) <= wakeGrace {
			continue
		}
		lv.wakeTry = time.Time{}
		if n.WakeFailed {
			continue // tried again for a waiting task, and reported before
		}
		n.WakeFailed = true
		c.recordNodeEvent(id, "wake_failed", "Did not wake", "No answer to Wake-on-LAN in time")
		c.saveNodesLocked()
		name := displayName(n)
		log.Printf("node %s (%s) was asleep and did not answer Wake-on-LAN within %s", id, name, wakeGrace)
		c.nt.mu.Lock()
		if c.nt.offlined == nil {
			c.nt.offlined = map[string]bool{}
		}
		c.nt.offlined[id] = true
		c.nt.mu.Unlock()
		go c.deliverNotification("node_offline", "Node did not wake", fmt.Sprintf("%s was asleep and did not answer Wake-on-LAN within %s. Check that Wake-on-LAN is on in its firmware and that the controller is on the same network segment, or wake it by hand.", name, formatIdleDuration(wakeGrace)), "")
	}
}

// wakeAsleep sends Wake-on-LAN to those of ids that are asleep and reports
// whether any of them may still come back (asleep, not failed). It is called
// again and again by a waiting request: the packet is sent again every
// wakeResend, and the wait for each node ends after wakeGrace.
func (c *Controller) wakeAsleep(ids []string) bool {
	now := time.Now()
	var send []string
	pending := false
	c.mu.Lock()
	for _, id := range ids {
		if !c.asleepLocked(id) {
			continue
		}
		pending = true
		if t := c.peekLiveLocked(id).woken; t.IsZero() || now.Sub(t) >= wakeResend {
			send = append(send, id)
		}
	}
	c.mu.Unlock()
	for _, id := range send {
		err := c.wakeNode(id)
		switch {
		case err != nil:
			log.Printf("waking sleeping node %s: %v", id, explainErr(err))
			c.mu.Lock()
			c.wakeTryLocked(id, now, true) // the wait still ends after wakeGrace, with "did not wake"
			c.liveLocked(id).woken = now
			c.mu.Unlock()
		default:
			log.Printf("sent a Wake-on-LAN packet to sleeping node %s: a request needs it", id)
		}
	}
	return pending
}

// wakeSleepersFor wakes the sleeping nodes that could serve a request for pref
// ("auto", a node id or "model:<name>") passing want, and reports whether one
// may still come back, so the caller keeps waiting instead of failing with
// "no node". Nodes outside their working hours or paused stay asleep. One
// node is woken at a time: the others are tried only if it does not wake.
func (c *Controller) wakeSleepersFor(pref string, want func(string) bool) bool {
	model, byModel := strings.CutPrefix(pref, chatModelPref)
	now := time.Now()
	var ids []string
	c.mu.Lock()
	for id, n := range c.nodes {
		if !c.asleepLocked(id) || !n.Hours.open(now) {
			continue
		}
		hb := c.peekLiveLocked(id).hb // kept from before it slept; nil after a controller restart
		if hb != nil && (hb.Paused || hb.LoadedModel == "") {
			continue
		}
		if byModel {
			if hb != nil && hb.LoadedModel != model {
				continue
			}
		} else if pref != "" && pref != "auto" && id != pref {
			continue
		}
		ids = append(ids, id)
	}
	c.mu.Unlock()
	if want != nil {
		keep := ids[:0]
		for _, id := range ids {
			if c.hbOf(id) == nil && !(prefAuto(pref) && c.nodeByHand(id)) || want(id) { // with no heartbeat to judge by, waking is the cheap mistake
				keep = append(keep, id)
			}
		}
		ids = keep
	}
	if len(ids) == 0 {
		return false
	}
	sort.Strings(ids)
	one := ids[:1]
	c.mu.Lock()
	for _, id := range ids {
		if !c.peekLiveLocked(id).wakeTry.IsZero() { // stay with a node already on its way up
			one = []string{id}
			break
		}
	}
	c.mu.Unlock()
	return c.wakeAsleep(one)
}

// wakeForTyping is the warm-up for sleeping nodes: someone started typing a
// chat message and no connected node has a model for it, so a sleeping one is
// woken now and is back (or nearly) by the time the message is sent.
func (c *Controller) wakeForTyping(pref string) {
	if projectOnlyNode(pref) || pref == chatResearch {
		return
	}
	model, byModel := strings.CutPrefix(pref, chatModelPref)
	c.mu.Lock()
	served := false
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		hb := c.peekLiveLocked(id).hb
		if hb == nil || hb.Paused || hb.LoadedModel == "" {
			continue
		}
		if byModel && hb.LoadedModel != model {
			continue
		}
		if !byModel && pref != "" && pref != "auto" && id != pref || prefAuto(pref) && c.nodeByHandLocked(id) {
			continue
		}
		served = true
		break
	}
	c.mu.Unlock()
	if !served {
		c.wakeSleepersFor(pref, c.autoWant(pref, nil))
	}
}
