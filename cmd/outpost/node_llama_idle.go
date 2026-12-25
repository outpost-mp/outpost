package main

// Idle unload and wake. Split out of node_llama.go.

import (
	"context"
	"errors"
	"log"
	"time"
)

// ---------- idle unload ----------

func (l *llamaMgr) touch() {
	l.mu.Lock()
	l.lastUsed = time.Now()
	l.mu.Unlock()
}

func (l *llamaMgr) setIdleAfter(d time.Duration) {
	l.mu.Lock()
	l.idleAfter = d
	l.lastUsed = time.Now() // a changed setting starts a fresh wait
	l.mu.Unlock()
}

// coldModel is the model unloaded for idleness ("" when none).
func (l *llamaMgr) coldModel() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cold != nil && l.srv == nil {
		return l.cold.Name
	}
	return ""
}

// idleCheck unloads the model if it has been idle long enough. A pooled model is
// never unloaded: its helpers would have to be restarted by the controller.
func (l *llamaMgr) idleCheck(now time.Time) bool {
	l.mu.Lock()
	if l.idleAfter <= 0 || l.srv == nil || !l.ready || l.checking > 0 || l.busy > 0 || l.opts.pooled() ||
		now.Sub(l.lastUsed) < l.idleAfter {
		l.mu.Unlock()
		return false
	}
	idle := l.idleAfter
	name, epoch := l.goColdLocked()
	l.mu.Unlock()
	log.Printf("model %s was idle for %s; unloading it (it loads again on the next request)", name, formatIdleDuration(idle))
	l.finishCold(epoch)
	return true
}

// askedLocked is the load that was asked for, without what the node added on its own (the split of a
// model's experts, an 8-bit cache, a draft model): a reload makes those choices again. l.mu must be held.
func (l *llamaMgr) askedLocked() ModelLoad {
	if l.asked.Name == l.opts.Name {
		return l.asked
	}
	return l.opts
}

// goColdLocked remembers the loaded model for reloading and returns its name. l.mu must be held; the caller lets
// it go and then calls finishCold, which stops the process.
func (l *llamaMgr) goColdLocked() (string, int) {
	ml := l.askedLocked()
	l.cold = &ml // set before stopping, so a request arriving now waits and reloads
	return l.model, l.epoch
}

// finishCold stops the process unless a newer request (a load, an unload) came in since goColdLocked.
func (l *llamaMgr) finishCold(epoch int) {
	if l.stopEpoch(epoch) {
		l.n.resendHello()
	}
}

// errUnloadBusy and friends are the reasons unloadNow refuses; the tray shows them.
var (
	errUnloadNothing = errors.New("no model is loaded on this node")
	errUnloadLoading = errors.New("the model is still loading; try again when it is ready")
	errUnloadBusy    = errors.New("the model is answering a request; try again when the node is idle")
	errUnloadPooled  = errors.New("this model is pooled across nodes; unload it from the controller's Nodes page")
)

// unloadNow unloads the model at once, as an idle unload does: memory is freed and
// the model loads again on the next request for it. It refuses while the model is
// loading, answering a request or pooled (the controller owns pooled helpers).
// Callers check for running jobs first.
func (l *llamaMgr) unloadNow(why string) (string, error) {
	l.mu.Lock()
	switch {
	case l.srv == nil:
		l.mu.Unlock()
		return "", errUnloadNothing
	case l.opts.pooled():
		l.mu.Unlock()
		return "", errUnloadPooled
	case !l.ready || l.checking > 0: // checking: a speed check may be running a placement that is only being tried
		l.mu.Unlock()
		return "", errUnloadLoading
	case l.busy > 0:
		l.mu.Unlock()
		return "", errUnloadBusy
	}
	name, epoch := l.goColdLocked()
	l.mu.Unlock()
	log.Printf("unloading model %s (%s); it loads again on the next request", name, why)
	l.finishCold(epoch)
	return name, nil
}

func (l *llamaMgr) idleLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			l.idleCheck(now)
		}
	}
}

// wake loads the idle-unloaded model again when a request for it arrives.
func (l *llamaMgr) wake(model string) *ErrInfo {
	l.mu.Lock()
	cold := l.cold
	l.mu.Unlock()
	if cold == nil || (model != "" && model != cold.Name) {
		return nil
	}
	if l.isYielding() {
		return errf("inference_unavailable", true, "the GPU is in use by another program; the model loads again when it is free")
	}
	l.wakeMu.Lock()
	defer l.wakeMu.Unlock()
	l.mu.Lock()
	cold = l.cold
	l.mu.Unlock()
	if cold == nil {
		return nil // another request already reloaded it
	}
	log.Printf("request for idle-unloaded model %s; loading it again", cold.Name)
	ticket := l.beginLoad(cold.Name)
	if !l.loadWith(*cold, ticket, true) {
		return errf("inference_unavailable", true, "reloading %s was replaced by another load or an unload while it was starting; try again", cold.Name)
	}
	l.mu.Lock()
	ready, msg := l.ready, l.lastErr
	l.mu.Unlock()
	if !ready {
		if msg == "" {
			msg = "the model did not load"
		}
		// load() ends a failed start with stop(), which forgets the model. Put it back so the
		// node stays available and the next request tries again, instead of waiting for the
		// Nodes menu. Not when a newer request has stopped the server since (an Unload, lending memory): it
		// wants the model gone. A stop without a ticket (stopCore) marks this one stale and leaves no newest load.
		l.at("wake:failed")
		l.mu.Lock()
		undone := l.acted > ticket || (l.seq == ticket && l.newest == "")
		if l.srv == nil && l.cold == nil && !undone {
			l.cold = cold
		}
		l.mu.Unlock()
		l.n.resendHello()
		return errf("inference_unavailable", true, "reloading %s after idle unload failed: %s", cold.Name, msg)
	}
	return nil
}
