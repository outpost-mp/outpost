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
	poolNext   time.Time // its pool failed to load: the pool keeper leaves it alone until then (pool_retry.go)
	poolBack   time.Time // its pool failed on a newer llama.cpp build and on the one before: when (pool_newbuild.go)
	peerBad    time.Time // skipped as a source of model files until then: it served data that failed its hash
	lastSeen   time.Time // when it was last heard from in this run of the controller; nodes.json keeps a copy that is a few minutes old (LastSeenAt)
	gpuTry     time.Time // when its model was last loaded again to use its graphics card (gpu_unused.go)
	decideRan  time.Time // its last answer from the decision model (decide.go)

	update   *UpdateStatus       // the last update sent to it and how far that got (controller_update.go)
	op       *nodeOpView         // the operation it reported last: a download, a load, a runtime install
	opFinal  map[string]OpStatus // by op+"\x00"+target: the last final status of each operation, so a later one cannot hide it from its waiter
	tune     *tuneRun            // its last "Tune this model" run (controller_tune.go)
	hist     *nodeHist           // its charts: the last hour, and seven days of 5 minute points saved in nodehist.json
	why      *nodeWhy            // its drops, crashes and job results (node_why.go)
	newBuild *buildWatch         // a llama.cpp build that has not answered enough there yet (newbuild.go)
	mail     *mailBox            // which of its reports have arrived (link.go)

	conn       *nodeConn     // its connection; nil while it is offline
	hb         *Heartbeat    // its last heartbeat; nil until one came in this run of the controller
	poolFails  int           // how often its pool failed to load in a row (pool_retry.go)
	gpuTries   int           // how often that was tried in a row
	reserved   int           // calls holding it (see slotsLocked); `exclusive` while it is measured or tuned
	gaveUp     string        // a model whose copy from other nodes was given up here: it fails there now, which is no news
	peerCopies []string      // while it copies a model from other nodes: those nodes (sleep.go)
	placing    *placing      // an automatic load under way on it (chat_switch.go)
	lastCall   time.Time     // when a call last took a slot on it, or was seen holding one by the loan check (task_loans.go)
	unloading  *unloadedNode // while the node is being told of an Unload: what to put back if it cannot be told (unloadNotSentLocked)
	loanBack   []string      // while its previous model is being put back after a task: the tasks it was on loan to (task_loans.go)
	hand       int           // how often a person changed its model in this run of the controller (place_rules.go)
	setupEnd   time.Time     // when a model setup last ended here (endPipeline): a report older than this may still name the model from before
	loading    string        // the model it said, as it connected, that it is still loading (stillLoadingLocked)

	turnedDown map[string]turnedDown // by model: what the lineup does not load there for now (placement_skip.go)
	adopts     map[string]bool       // models found there that it was asked to take into the library, until it reports them done (model_found.go)

	engineAsk bool // an engine install is being prepared for it here (handleInstallEngine)

	clockSkew time.Duration // its clock minus the controller's, from its heartbeats
	hasSkew   bool          // a heartbeat with a time has come
}

func (lv *nodeLive) setSkew(d time.Duration) { lv.clockSkew, lv.hasSkew = d, true }

// skew is how far the node's clock is off, and whether that is known.
func (lv *nodeLive) skew() (time.Duration, bool) { return lv.clockSkew, lv.hasSkew }

// finals is the node's map of final operation statuses, made when there is none. Call it on a record from liveLocked.
func (lv *nodeLive) finals() map[string]OpStatus {
	if lv.opFinal == nil {
		lv.opFinal = map[string]OpStatus{}
	}
	return lv.opFinal
}

// opsViewLocked is every node's last reported operation by node id, as the web UI reads it. c.mu must be held.
func (c *Controller) opsViewLocked() map[string]*nodeOpView {
	out := map[string]*nodeOpView{}
	for id, lv := range c.lives {
		if lv.op != nil {
			out[id] = lv.op
		}
	}
	return out
}

// onlineCountLocked is how many nodes are connected. c.mu must be held.
func (c *Controller) onlineCountLocked() int {
	n := 0
	for _, lv := range c.lives {
		if lv.conn != nil {
			n++
		}
	}
	return n
}

// placingAnyLocked says whether an automatic load is under way on any node. c.mu must be held.
func (c *Controller) placingAnyLocked() bool {
	for _, lv := range c.lives {
		if lv.placing != nil {
			return true
		}
	}
	return false
}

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
