package main

// Pausing a model download on a node. The controller sends model.fetch.stop; the running fetchModel is
// cancelled, keeps its .part files and reports state "paused". Loading the model again continues it.

import "context"

// registerFetch records a running download so stopFetch can cancel it; the returned func forgets it.
func (n *Node) registerFetch(name string, cancel context.CancelFunc) func() {
	n.fetchMu.Lock()
	if n.fetchStops == nil {
		n.fetchStops = map[string]*fetchStop{}
	}
	mine := &fetchStop{cancel: cancel}
	n.fetchStops[name] = mine
	n.fetchMu.Unlock()
	return func() {
		n.fetchMu.Lock()
		if n.fetchStops[name] == mine { // a newer download of the same model keeps its own handle
			delete(n.fetchStops, name)
		}
		n.fetchMu.Unlock()
	}
}

type fetchStop struct{ cancel context.CancelFunc }

func (n *Node) stopFetch(name string) {
	n.fetchMu.Lock()
	fs := n.fetchStops[name]
	n.fetchMu.Unlock()
	if fs != nil {
		fs.cancel()
	}
}
