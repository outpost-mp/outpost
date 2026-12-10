package main

// Pausing a model download on a node. The controller sends model.fetch.stop; the running fetchModel is
// cancelled, keeps its .part files and reports state "paused". Loading the model again continues it.

import "context"

// registerFetch records a running download so stopFetch can cancel it; the returned func forgets it.
func (n *Node) registerFetch(name string, cancel context.CancelFunc) func() {
	n.fetchMu.Lock()
	if n.fetchStops == nil {
		n.fetchStops = map[string]context.CancelFunc{}
	}
	n.fetchStops[name] = cancel
	n.fetchMu.Unlock()
	return func() {
		n.fetchMu.Lock()
		delete(n.fetchStops, name)
		n.fetchMu.Unlock()
	}
}

func (n *Node) stopFetch(name string) {
	n.fetchMu.Lock()
	cancel := n.fetchStops[name]
	n.fetchMu.Unlock()
	if cancel != nil {
		cancel()
	}
}
