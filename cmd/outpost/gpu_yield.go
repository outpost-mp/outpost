package main

// Yield the GPU to other programs (a game on the same desktop): when the node
// is not answering anything and the GPU stays busy for yieldHotFor, the model
// is unloaded to free VRAM, as an idle unload does. The node reports itself as
// not ready meanwhile, so the controller sends it no work. When the GPU has
// been quiet for yieldQuietFor the model loads again by itself. On by default
// (a per-node switch on the Nodes page). Utilisation comes from the heartbeat
// sample, so it adds no polling, and image generation on the same node counts
// as "another program".
//
// A game that is known by its program (node_games.go) needs no busy stretch:
// the model makes room as soon as the node is idle, stays away while the game
// runs, also in its menus, and comes back a minute after it ended. A "game"
// that leaves the GPU alone for yieldGameIdle is taken for a tool, or for a
// game nobody plays, and ignored until it ends or keeps the GPU busy.

import (
	"log"
	"slices"
	"time"
)

const (
	yieldHotPct   = 35
	yieldQuietPct = 10
	yieldHotFor   = 30 * time.Second
	yieldQuietFor = 5 * time.Minute
	yieldGoneFor  = time.Minute      // quiet after a known game ended
	yieldGameIdle = 30 * time.Minute // a game that runs and leaves the GPU alone this long
	yieldRetry    = 30 * time.Second // after an unload that was refused
)

type yieldAction int

const (
	yieldNone yieldAction = iota
	yieldUnload
	yieldReload
)

type gpuYield struct {
	on       bool
	yielding bool
	since    time.Time // start of the current hot (before yielding) or quiet (while yielding) stretch
	game     bool      // yielding to a game that runs now
	gone     bool      // yielding, and the game it was for has ended
	wasCold  bool      // no model was loaded when it began: nothing to load again
	ignored  []string  // "games" that left the GPU alone for yieldGameIdle
	retryAt  time.Time // no unload for a game before this
}

// yieldIn is what one look at the machine and at the node's own model found.
type yieldIn struct {
	pct    int      // the busiest GPU
	known  bool     // pct is a reading; without one a game counts as busy
	looked bool     // the running programs were looked at; without it, no games means nothing
	games  []string // the games that run
	ours   bool     // the node's own work could be using the GPU
	loaded bool     // a model is loaded
	pooled bool     // and it is spread over several nodes: only the controller can take it apart
	cold   bool     // the model is unloaded and loads on the next request
}

// step says what to do after a look at the machine.
func (y *gpuYield) step(in yieldIn, now time.Time) yieldAction {
	if !y.on {
		was := y.yielding
		act := y.end()
		*y = gpuYield{}
		if was {
			return act
		}
		return yieldNone
	}
	if in.looked { // one that has ended is a new game when it starts again
		y.ignored = slices.DeleteFunc(y.ignored, func(g string) bool { return !slices.Contains(in.games, g) })
	}
	game := y.playing(in) != ""
	mine := in.loaded && !in.pooled // a model that may be unloaded
	if y.yielding && in.loaded {    // somebody loaded a model meanwhile: look again from the start
		y.end()
	}
	if y.yielding {
		if game != y.game && (in.looked || game) {
			y.game, y.gone, y.since = game, !game, time.Time{}
		}
		if in.pct >= yieldQuietPct || game && !in.known {
			y.since = time.Time{}
			return yieldNone
		}
		if y.since.IsZero() {
			y.since = now
		}
		need := yieldQuietFor
		switch {
		case game:
			need = yieldGameIdle
		case y.gone:
			need = yieldGoneFor
		}
		if now.Sub(y.since) < need {
			return yieldNone
		}
		if game {
			y.ignored = slices.Clone(in.games)
		}
		return y.end()
	}
	if game && !in.ours && (mine || in.cold) && !now.Before(y.retryAt) {
		y.yielding, y.game, y.wasCold, y.since = true, true, !mine, time.Time{}
		if mine {
			return yieldUnload
		}
		return yieldNone
	}
	if in.ours || !mine || in.pct < yieldHotPct {
		y.since = time.Time{}
		return yieldNone
	}
	if y.since.IsZero() {
		y.since = now
	}
	if now.Sub(y.since) >= yieldHotFor {
		y.yielding, y.since, y.ignored = true, time.Time{}, nil // whatever was ignored is busy now
		y.game = len(in.games) > 0
		return yieldUnload
	}
	return yieldNone
}

// playing is the first game that runs and is not ignored, "" for none.
func (y *gpuYield) playing(in yieldIn) string {
	for _, g := range in.games {
		if !slices.Contains(y.ignored, g) {
			return g
		}
	}
	return ""
}

// end stops yielding and says whether the model loads again.
func (y *gpuYield) end() yieldAction {
	act := yieldReload
	if y.wasCold {
		act = yieldNone
	}
	y.yielding, y.game, y.gone, y.wasCold, y.since = false, false, false, false, time.Time{}
	return act
}

func (l *llamaMgr) setYield(on bool) {
	l.yieldMu.Lock()
	l.yield.on = on
	l.yieldMu.Unlock()
}

func (l *llamaMgr) isYielding() bool {
	l.yieldMu.Lock()
	defer l.yieldMu.Unlock()
	return l.yield.yielding
}

// yieldState says whether the node yields its GPU, and whether to a game.
func (l *llamaMgr) yieldState() (yielding, game bool) {
	l.yieldMu.Lock()
	defer l.yieldMu.Unlock()
	return l.yield.yielding, l.yield.game
}

func (l *llamaMgr) yieldOn() bool {
	l.yieldMu.Lock()
	defer l.yieldMu.Unlock()
	return l.yield.on
}

// gpuSeen is what other programs do with this machine's GPU, for yieldObserve. The running programs are looked at only
// when it matters: with the switch on, a GPU, and a model that is in the way or was.
func (n *Node) gpuSeen(hb *Heartbeat, now time.Time) yieldIn {
	var in yieldIn
	for _, u := range hb.GPUUtilPct {
		in.pct = max(in.pct, u)
	}
	for _, b := range hb.VRAMUsedBytes { // a card that cannot be read shows 0 for everything
		in.known = in.known || b > 0
	}
	if len(hb.GPUUtilPct) > 0 && n.llama.yieldOn() && (hb.LoadedModel != "" || n.llama.isYielding()) {
		in.looked, in.games = true, n.games.now(now)
	}
	return in
}

// yieldObserve is called with each heartbeat's look at the GPU.
func (l *llamaMgr) yieldObserve(in yieldIn, now time.Time) {
	// Heartbeats are also sent out of turn, for one by the unload below: that one must not look at a model that is
	// halfway gone.
	if !l.yieldTurn.TryLock() {
		return
	}
	defer l.yieldTurn.Unlock()
	l.mu.Lock()
	// checking: the speed checks of a load: they keep the GPU busy without a request
	in.ours = l.busy > 0 || l.checking > 0 || now.Sub(l.lastUsed) < 20*time.Second
	in.loaded = l.cmd != nil && l.ready && l.cold == nil // cold is set before a server is stopped for idleness
	in.pooled = in.loaded && l.opts.pooled()
	in.cold = l.cmd == nil && l.cold != nil
	l.mu.Unlock()
	l.yieldMu.Lock()
	was := l.yield.yielding
	act := l.yield.step(in, now)
	game := l.yield.yielding && l.yield.game
	name := l.yield.playing(in)
	l.yieldMu.Unlock()
	if game && !was {
		log.Printf("a game is running (%s): the model stays unloaded until it ends", name)
	}
	switch act {
	case yieldUnload:
		if _, err := l.unloadNow("another program is using the GPU"); err != nil {
			l.yieldMu.Lock()
			l.yield.end() // could not unload now; look again
			l.yield.retryAt = now.Add(yieldRetry)
			l.yieldMu.Unlock()
			log.Printf("making room for another program on the GPU did not work: %v", explainErr(err))
		}
	case yieldReload:
		go func() {
			log.Printf("gpu yield: the GPU is free again; loading the model")
			if e := l.wake(""); e != nil {
				log.Printf("gpu yield: reload failed: %v", e.Message)
			}
		}()
	}
}
