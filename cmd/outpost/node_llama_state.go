package main

// What the chat model is doing right now, as one word. It follows from several fields of llamaMgr (srv, ready, cold,
// noRoom, testing); every place that needs more than "is there a program?" asks here, so that two of them cannot
// disagree about what "loaded" means.

// llamaState is what the chat model is doing.
type llamaState int

const (
	llamaNone     llamaState = iota // no model: none was loaded, or it was unloaded for good
	llamaCold                       // unloaded for a while (idle, or making room): the next request loads it again
	llamaEnded                      // its server ended by itself: it is started again in a moment, or that was given up
	llamaNoRoom                     // the same, for lack of memory: nothing more is tried
	llamaStarting                   // its server runs and does not answer yet
	llamaTesting                    // it answers, and only the node's own questions may ask it: the test of a pool (node_poolcheck.go), or a speed check, which stops it again (node_speccheck.go, node_moecheck.go)
	llamaReady                      // it answers
)

// answers says whether the server answers questions, if only the node's own.
func (s llamaState) answers() bool { return s == llamaReady || s == llamaTesting }

// running says whether there is a server program.
func (s llamaState) running() bool { return s == llamaStarting || s.answers() }

// stateLocked is the chat model's state. l.mu must be held.
func (l *llamaMgr) stateLocked() llamaState {
	switch {
	case l.srv != nil && !l.ready:
		return llamaStarting
	case l.srv != nil && (l.testingLocked() || l.checking > 0):
		return llamaTesting
	case l.srv != nil:
		return llamaReady
	case l.cold != nil:
		return llamaCold
	case l.model == "": // an unload forgets the name, a server that ends by itself leaves it
		return llamaNone
	case l.noRoom:
		return llamaNoRoom
	}
	return llamaEnded
}

// llamaView is the chat model as others see it.
type llamaView struct {
	state   llamaState
	model   string // the model that runs, or is to be loaded again (llamaCold); "" for the other states
	pooled  bool   // it runs, pooled
	blind   bool   // that model was loaded while no graphics card was found
	noPics  bool   // that model runs without its picture part (node_pictures.go)
	busy    int
	lastErr string
}

// look is the chat model right now, read in one locked step: asked one thing after the other, a model that is loaded
// again in between was neither running nor asleep.
func (l *llamaMgr) look() llamaView {
	l.mu.Lock()
	defer l.mu.Unlock()
	v := llamaView{state: l.stateLocked(), blind: l.blind, busy: l.busy, lastErr: l.lastErr}
	switch {
	case v.state.running():
		v.model, v.pooled, v.noPics = l.model, l.opts.pooled(), l.opts.noPictures
	case v.state == llamaCold:
		v.model = l.cold.Name
		v.noPics = l.opts.Name == v.model && l.opts.noPictures
	}
	return v
}
