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
	if l.idleAfter != d { // the controller sends its settings again at every connection
		l.idleAfter, l.lastUsed = d, time.Now() // a changed setting starts a fresh wait
	}
	l.mu.Unlock()
}

// coldModel is the model unloaded for idleness ("" when none).
func (l *llamaMgr) coldModel() string {
	if v := l.look(); v.state == llamaCold {
		return v.model
	}
	return ""
}

// inUseLocked says why the chat model cannot be taken away right now, or nil when nothing stands in the way: it is loaded
// and ready, no request is being answered, no speed check runs, and it is not pooled (its helpers belong to the
// controller). Everything that unloads the model for a while asks this, through goCold; a new count or state that stands
// in the way goes here and nowhere else. l.mu must be held.
func (l *llamaMgr) inUseLocked() error {
	s := l.stateLocked()
	switch {
	case !s.running():
		return errUnloadNothing
	case l.opts.pooled():
		return errUnloadPooled
	case !s.answers() || l.checking > 0: // checking: a speed check may be running a placement that is only being tried
		return errUnloadLoading
	case l.busy > 0:
		return errUnloadBusy
	}
	return nil
}

// goCold unloads the model and remembers it, so that the next request for it loads it again. first, when set, is what
// else the caller asks, before inUseLocked. as is the load to remember, when it is another one than was asked for last.
//
// The look, the note of what to load again and the taking away are one locked step (stopCore), and a request counts
// itself under the same lock (takeTurn): it either is seen here, or finds the model unloaded and loads it again.
func (l *llamaMgr) goCold(first func() error, as *ModelLoad) (name string, err error) {
	_, ok := l.stopCore(func() bool {
		if first != nil {
			err = first()
		}
		if err == nil {
			err = l.inUseLocked()
		}
		if err != nil {
			return false
		}
		ml := l.askedLocked()
		if as != nil && as.Name == ml.Name {
			ml = *as
		}
		name, l.cold = l.model, &ml
		return true
	}, false, -1)
	if ok {
		l.n.resendHello()
	}
	return name, err
}

// errNotIdle is idleCheck's own reason to leave the model alone.
var errNotIdle = errors.New("the model was used a moment ago, or stays loaded")

// idleCheck unloads the model if it has been idle long enough.
func (l *llamaMgr) idleCheck(now time.Time) bool {
	var idle time.Duration
	name, err := l.goCold(func() error {
		if idle = l.idleAfter; idle <= 0 || now.Sub(l.lastUsed) < idle {
			return errNotIdle
		}
		return nil
	}, nil)
	if err != nil {
		return false
	}
	log.Printf("model %s was idle for %s and is unloaded (it loads again on the next request)", name, formatIdleDuration(idle))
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

// errUnloadBusy and friends are the reasons inUseLocked gives; the tray shows them.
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
	name, err := l.goCold(nil, nil)
	if err != nil {
		return "", err
	}
	log.Printf("model %s is unloaded (%s); it loads again on the next request", name, why)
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
