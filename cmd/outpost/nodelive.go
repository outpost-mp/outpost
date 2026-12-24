package main

import "time"

// nodeLive is what the controller knows about one node while it runs and does not save with the node list: when it
// was last asked to do something, until when it is left alone, how far its clock is off. It is all guarded by c.mu.
//
// One record per node replaces a map per fact. Removing a node is then one delete (handleNodeDelete), and a new
// fact about a node cannot be forgotten there. A time that is zero means "never" or "not now".
type nodeLive struct {
	warmed     time.Time // when it was last asked to load its idle-unloaded model back (chat_warm.go)
	woken      time.Time // when the last Wake-on-LAN packet went out (wol.go)
	wakeTry    time.Time // being woken: when the first packet of this try went out (sleep.go)
	restarts   time.Time // when a restart was asked for (controller_update.go)
	cooldown   time.Time // left alone until then, after a job failed there (tasks_calls.go)
	updateTold time.Time // when its last failed update was notified (updateNoteDueLocked)
	poolStale  time.Time // a pooled main node: when it or a helper reconnected (controller_models_pool.go)
	peerBad    time.Time // skipped as a source of model files until then: it served data that failed its hash
	decideRan  time.Time // its last answer from the decision model (decide.go)

	clockSkew time.Duration // its clock minus the controller's, from its heartbeats
	hasSkew   bool          // a heartbeat with a time has come
}

func (lv *nodeLive) setSkew(d time.Duration) { lv.clockSkew, lv.hasSkew = d, true }
func (lv *nodeLive) clearSkew()              { lv.clockSkew, lv.hasSkew = 0, false }

// skew is how far the node's clock is off, and whether that is known.
func (lv *nodeLive) skew() (time.Duration, bool) { return lv.clockSkew, lv.hasSkew }

// liveLocked returns the node's record to write to, making it when there is none. c.mu must be held.
func (c *Controller) liveLocked(id string) *nodeLive {
	lv := c.lives[id]
	if lv == nil {
		if c.lives == nil {
			c.lives = map[string]*nodeLive{}
		}
		lv = &nodeLive{}
		c.lives[id] = lv
	}
	return lv
}

// peekLiveLocked returns the node's record to read, or to clear a fact in: when the node has none it is an empty
// one that nothing keeps, so a look at a node never makes a record. c.mu must be held.
func (c *Controller) peekLiveLocked(id string) *nodeLive {
	if lv := c.lives[id]; lv != nil {
		return lv
	}
	return &nodeLive{}
}
