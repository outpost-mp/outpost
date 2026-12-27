package main

// Pausing a model download on a node. The controller sends model.fetch.stop; every download of that model asked for so
// far is cancelled, the one that runs and those that wait for it (oneCopy). The .part files stay and the state is
// "paused". Loading the model again continues it.

import "context"

// fetchAsked runs a model download the controller asks for. It is noted here, in the order in which the controller's
// messages arrive, so a stop that follows reaches it also before it has begun.
func (n *Node) fetchAsked(mf ModelFetch) {
	ctx, forget := n.registerFetch(mf.Name)
	end := n.opBegin("model.fetch", mf.Name)
	go func() { defer end(); defer forget(); defer n.oneCopy("model " + mf.Name)(); n.fetchModelUntil(ctx, mf) }()
}

// fetchModel is one download, for a caller that waits for it.
func (n *Node) fetchModel(mf ModelFetch) {
	ctx, forget := n.registerFetch(mf.Name)
	defer forget()
	n.fetchModelUntil(ctx, mf)
}

// registerFetch notes a download so stopFetch can cancel it; the returned func forgets it.
func (n *Node) registerFetch(name string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	mine := &fetchStop{cancel: cancel}
	n.fetchMu.Lock()
	defer n.fetchMu.Unlock()
	if n.fetchStops == nil {
		n.fetchStops = map[string]map[*fetchStop]bool{}
	}
	if n.fetchStops[name] == nil {
		n.fetchStops[name] = map[*fetchStop]bool{}
	}
	n.fetchStops[name][mine] = true
	return ctx, func() {
		cancel()
		n.fetchMu.Lock()
		defer n.fetchMu.Unlock()
		if delete(n.fetchStops[name], mine); len(n.fetchStops[name]) == 0 {
			delete(n.fetchStops, name)
		}
	}
}

type fetchStop struct{ cancel context.CancelFunc }

func (n *Node) stopFetch(name string) {
	n.fetchMu.Lock()
	defer n.fetchMu.Unlock()
	for fs := range n.fetchStops[name] {
		fs.cancel()
	}
}
