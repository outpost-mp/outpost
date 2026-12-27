package main

import (
	"time"
)

// The rules for choosing a node and changing its model, in one place. docs/placement-rules.md lists who may load,
// keep and unload a model and the rules that hold whatever the order of events; place_orders_test.go runs random
// orders against them. What is here:
//
//   - nodeLook: everything that decides whether Outpost may change a node's model by itself right now, read once, and
//     its two answers, never (the node's settings rule it out) and wait (not at this moment);
//   - the uses (placeUse): keeping a role ready, a chat or a request that needs another model, a second copy of a
//     busy model. They differ only in which model a node may lose, and that is in mayLose;
//   - borrowing (borrowLocked): a model that a request loads over the one a node ran is on loan, and the node gets
//     its own model back when the borrowed one was left alone for borrowQuiet (task_loans.go does the putting back);
//   - a person's Load or Unload wins over every load that no person started (handLocked, changedByHand).
//
// The planners that use it: planEmptyNode (placement.go), planChatLoadFor (chat_switch.go), planNamedModelLocked
// (api_models.go), planCopyLocked (api_copies.go). A person's own actions (Load, Unload, Pick best for the whole
// cluster, Undo, "load X" typed in a chat) do not ask it: a person may change a node that is busy.

// placeUse is what an automatic change of a node's model is for.
type placeUse int

const (
	placeFill   placeUse = iota // a role that is kept ready: only on a node that runs no model
	placeSwitch                 // a chat on Auto, or a request that names a model: it may replace a model that nobody is using
	placeCopy                   // a second copy of a busy model: no model, or one that was stopped for idleness and that another node has too
)

// nodeLook is what Outpost knows about a node at one moment, as far as changing its model goes.
type nodeLook struct {
	known  bool // it is connected, has said hello and has reported
	manual bool // its Model control is Manual
	engine bool // a model server of its owner's, or vLLM, answers there
	pooled bool // it runs a pooled model, or lends memory to one

	paused   bool // by a person, or a laptop on battery or too hot
	yielding bool // its graphics card is with a game or another program
	closed   bool // outside its working hours
	setup    bool // a model is being set up on it
	claimed  bool // an automatic load is planned for it and about to start
	back     bool // its own model is being put back after borrowed use
	inUse    bool // a call holds a slot on it
	answers  bool // it says that it is answering
	benching bool // a speed test runs on it
	picture  bool // it makes a picture, or is being made ready for one
	cooling  bool // a call just failed on it
	restarts bool // it was asked to restart and has not been back since
	warmed   bool // somebody is typing: its model is on the way back into memory

	loaded   string // the model it reports
	idled    bool   // that model was stopped for idleness
	unsure   bool   // a setup ended here after its last report, which names another model than it was told to load: what it runs is not known until it reports again
	lent     bool   // what it was last told to load is borrowed (LoadPrefs.Loan): its own model comes back
	coming   string // it reports none, and this one is on its way back (it has just connected, or restarts)
	switched bool   // its model was changed for a request less than chatSwitchCool ago
}

// nodeLookLocked reads the facts. helpers is from helperNodesLocked. c.mu must be held.
func (c *Controller) nodeLookLocked(id string, helpers map[string]bool, now time.Time) nodeLook {
	n, hb := c.nodes[id], c.peekLiveLocked(id).hb
	if n == nil || c.peekLiveLocked(id).conn == nil || n.Hello == nil || hb == nil {
		return nodeLook{}
	}
	l := nodeLook{
		known:    true,
		manual:   !n.chatSwitchOn(),
		engine:   c.engineLocked(id),
		pooled:   len(n.Pool) > 0 || helpers[id],
		paused:   hb.Paused,
		yielding: hb.GPUYielding,
		closed:   !n.Hours.open(now),
		setup:    c.pipelines[id] != nil || c.stillLoadingLocked(id),
		claimed:  c.claimedLocked(id),
		back:     c.peekLiveLocked(id).loanBack != nil,
		inUse:    c.peekLiveLocked(id).reserved > 0,
		answers:  hb.InferenceBusy != 0,
		benching: n.Benching,
		picture:  c.pictureComing(id),
		cooling:  now.Before(c.peekLiveLocked(id).cooldown),
		restarts: c.restartingLocked(id, now),
		warmed:   now.Sub(c.peekLiveLocked(id).warmed) < warmCooldown,
		loaded:   hb.LoadedModel,
		idled:    hb.IdleUnloaded,
		lent:     n.LoadPrefs != nil && n.LoadPrefs.Loan != nil,
		unsure:   c.reportIsOldLocked(id),
	}
	if l.loaded == "" {
		l.coming = c.modelComingBackLocked(id, now)
	} else {
		l.switched = now.Sub(c.chatSw.switchedAt(id)) < chatSwitchCool
	}
	return l
}

// reportIsOldLocked: a setup ended on the node after its last report, and the report does not name the model the node
// was told to load. Reports come every 10 seconds, so for that long the node still names the model from before (or
// none). A load that failed is known by the node's last operation, and then the report is as good as any. c.mu must be held.
func (c *Controller) reportIsOldLocked(id string) bool {
	n, hb := c.nodes[id], c.peekLiveLocked(id).hb
	if n == nil || hb == nil || n.LoadPrefs == nil || n.LoadPrefs.Name == hb.LoadedModel || !hb.recv.Before(c.peekLiveLocked(id).setupEnd) {
		return false
	}
	op := c.peekLiveLocked(id).op
	return op == nil || op.Target != n.LoadPrefs.Name || op.State != "failed"
}

// Why a node's model is not changed. The words are for people (an API answer, a chat's note).
const (
	lookManual   = "its Model control is Manual"
	lookEngine   = "a model server of its own answers there"
	lookPooled   = "it is part of a memory pool"
	lookAway     = "it is offline"
	lookPaused   = "it is paused"
	lookYielding = "a game or another program is using its GPU"
	lookClosed   = "it is outside its working hours"
	lookSetup    = "a model is being set up on it"
	lookInUse    = "it is answering"
	lookPicture  = "it is making a picture"
	lookBench    = "a speed test is running on it"
	lookRestart  = "it is restarting"
	lookComing   = "it is loading its own model again"
	lookCooling  = "a call just failed on it"
)

// never says why Outpost does not change this node's model by itself at all, as things are set up; "" when it may.
func (l nodeLook) never() string {
	switch {
	case !l.known:
		return lookAway
	case l.manual:
		return lookManual
	case l.engine:
		return lookEngine
	case l.pooled:
		return lookPooled
	}
	return ""
}

// wait says why Outpost does not change this node's model at this moment; "" when nothing is in the way. Every reason
// here passes by itself or with a person's help on the node, so whoever asks may try again later. The order is the
// order of the rules:
//  1. a node that takes no work (paused, its card given away, outside its hours) gets no model either;
//  2. one change at a time: not while a model is set up there, a load is planned or its own model is on the way back;
//  3. nothing takes a model that is answering, or the memory of a node that is busy with something else. What counts
//     is the slots that calls hold (inUse), which is exact. The node's own word (answers) can be 10 seconds old, and
//     warmed is set by a person who types, often the one whose message needs the change: only a second copy, which
//     nobody waits for by name, stays away for those (soft);
//  4. a node that has only just come back says first what it loads by itself.
func (l nodeLook) wait() string {
	switch {
	case l.paused:
		return lookPaused
	case l.yielding:
		return lookYielding
	case l.closed:
		return lookClosed
	case l.setup || l.claimed || l.back || l.unsure:
		return lookSetup
	case l.inUse:
		return lookInUse
	case l.picture:
		return lookPicture
	case l.benching:
		return lookBench
	case l.cooling:
		return lookCooling
	case l.restarts:
		return lookRestart
	case l.coming != "":
		return lookComing
	}
	return ""
}

// soft says that the node may be about to answer, or has only just stopped: no reason to refuse a request that needs
// the node, but one to put a second copy elsewhere.
func (l nodeLook) soft() bool { return l.answers || l.warmed }

// long says whether what wait names can last for hours (a pause, a game, working hours), so that asking again in a
// few seconds is no use.
func (l nodeLook) long() bool { return l.paused || l.yielding || l.closed }

// mayLose says whether the use may take the model the node reports, and if not, whether that passes by itself (soon).
// A node without a model has nothing to lose. elsewhere: another node that answers has the same model.
func (l nodeLook) mayLose(use placeUse, elsewhere bool) (ok, soon bool) {
	if l.loaded == "" {
		return true, false
	}
	switch use {
	case placeSwitch:
		return !l.switched, l.switched // a model that was just loaded for a request is given its time
	case placeCopy:
		return l.idled && !l.switched && elsewhere, false
	}
	return false, false // placeFill: a role is only ever put on a node that runs nothing
}

// ---- borrowing ----

// loanRequest is the Task of a loan that no task holds: a chat or a request loaded the model over the one the node
// ran. An older controller reads such a loan as one whose task is gone, and puts the node's model back in its own
// time, which is right too.
const loanRequest = ""

// borrowQuiet is how long a model that a request borrowed a node for must be left alone before the node gets its own
// model back. Longer than a task's loanQuiet: a person who chats with it comes back to it, and a load takes minutes.
// A variable so that tests need not wait.
var borrowQuiet = 30 * time.Minute

// quiet is how long the node must have been left alone before its model goes back.
func (ln *TaskLoan) quiet() time.Duration {
	if ln.onlyRequests() {
		return borrowQuiet
	}
	return loanQuiet
}

// onlyRequests: no task is among those the node was borrowed for.
func (ln *TaskLoan) onlyRequests() bool {
	for _, w := range ln.all() {
		if w.Task != loanRequest {
			return false
		}
	}
	return true
}

// borrowLocked is the note for a request's load that is about to start on a node. Without a note (nil) the loaded
// model simply stays, as a model on an empty node always did: the node has no model of its own to give back, or the
// request names the node's own model. In the second case home is how the node ran it before it was borrowed (its own
// context and settings), when only requests borrowed it since: the load uses that, and the node is as it was.
// c.mu must be held.
func (c *Controller) borrowLocked(id, model string) (ln *TaskLoan, home *ModelLoad) {
	ln = c.newLoanLocked(id, loanRequest, model)
	if ln.Prev == nil && len(ln.Was) == 0 {
		return nil, nil
	}
	if ln.Prev != nil && ln.Prev.Name == model && ln.onlyRequests() {
		if len(ln.Was) == 0 {
			return nil, nil // the same model again (with another context, say): nothing was borrowed
		}
		back := *ln.Prev
		back.Loan = nil
		return nil, &back
	}
	return ln, nil
}

// ---- a person's choice wins ----

// handLocked notes that a person changed the node's model (Load, Unload). An automatic load that was planned before
// it and has not begun gives up (changedByHand), so that it does not replace what the person just chose. c.mu must be held.
func (c *Controller) handLocked(id string) { c.liveLocked(id).hand++ }

// handSeq is the count of a person's changes to the node, to compare later.
func (c *Controller) handSeq(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLiveLocked(id).hand
}
