package main

import (
	"testing"
	"time"
)

// yieldWalk drives a gpuYield through a list of looks, each a while after the one before.
type yieldWalk struct {
	t   *testing.T
	y   gpuYield
	now time.Time
}

func (w *yieldWalk) look(after time.Duration, in yieldIn, want yieldAction, why string) {
	w.t.Helper()
	w.now = w.now.Add(after)
	if got := w.y.step(in, w.now); got != want {
		w.t.Fatalf("%s: action %d, want %d (%+v)", why, got, want, w.y)
	}
}

func newYieldWalk(t *testing.T) *yieldWalk {
	return &yieldWalk{t: t, y: gpuYield{on: true}, now: time.Now()}
}

func gameLook(pct int, games ...string) yieldIn {
	return yieldIn{pct: pct, known: true, looked: true, games: games}
}

func withModel(in yieldIn) yieldIn { in.loaded = true; return in }

// A known game gets the card at once, keeps it in its menus, and the model is back a minute after it ended.
func TestTheModelMakesRoomForAGame(t *testing.T) {
	w := newYieldWalk(t)
	busy := withModel(gameLook(0, "Game"))
	busy.ours = true
	w.look(0, busy, yieldNone, "an answer is being written")
	pooled := withModel(gameLook(0, "Game"))
	pooled.pooled = true
	w.look(time.Second, pooled, yieldNone, "a pooled model is the controller's to take apart")
	w.look(time.Second, withModel(gameLook(0, "Game")), yieldUnload, "a game")
	if !w.y.game {
		t.Error("not said to be a game")
	}
	w.look(time.Second, gameLook(2, "Game"), yieldNone, "in its menu")
	w.look(yieldQuietFor+time.Minute, gameLook(2, "Game"), yieldNone, "a long time in its menu")
	w.look(time.Second, gameLook(60, "Game"), yieldNone, "played")
	unread := gameLook(0, "Game")
	unread.known = false
	w.look(yieldGameIdle*2, unread, yieldNone, "the card cannot be read: the game counts as busy")
	w.look(time.Second, yieldIn{pct: 0, known: true}, yieldNone, "a look without the programs says nothing about the game")
	if !w.y.game {
		t.Error("taken for ended although the programs were not looked at")
	}
	w.look(time.Second, gameLook(2), yieldNone, "it ended")
	w.look(yieldGoneFor-time.Second, gameLook(2), yieldNone, "not a minute yet")
	w.look(time.Second, gameLook(2), yieldReload, "a minute after")
	if w.y.yielding || w.y.game || w.y.gone {
		t.Errorf("%+v", w.y)
	}
}

// After a game ended, something else that keeps the card busy puts the reload off.
func TestReloadWaitsForAQuietCard(t *testing.T) {
	w := newYieldWalk(t)
	w.look(0, withModel(gameLook(0, "Game")), yieldUnload, "a game")
	w.look(time.Second, gameLook(0), yieldNone, "ended")
	w.look(50*time.Second, gameLook(yieldQuietPct), yieldNone, "another program at the limit")
	w.look(20*time.Second, gameLook(yieldQuietPct-1), yieldNone, "quiet again: the minute starts now")
	w.look(yieldGoneFor, gameLook(yieldQuietPct-1), yieldReload, "a quiet minute")
}

// What runs like a game but leaves the card alone for half an hour is a tool: the model comes back and stays, until
// that program has ended and is started again, or keeps the card busy.
func TestAProgramThatIsNoGameIsIgnored(t *testing.T) {
	w := newYieldWalk(t)
	w.look(0, withModel(gameLook(0, "Tool")), yieldUnload, "it looks like a game")
	w.look(time.Second, gameLook(1, "Tool"), yieldNone, "idle")
	w.look(yieldGameIdle-time.Second, gameLook(1, "Tool"), yieldNone, "not half an hour yet")
	w.look(time.Second, gameLook(1, "Tool"), yieldReload, "half an hour idle")
	w.look(time.Minute, withModel(gameLook(1, "Tool")), yieldNone, "still running: ignored")
	w.look(time.Second, withModel(yieldIn{pct: 1, known: true}), yieldNone, "a look without the programs forgets nothing")
	w.look(time.Second, withModel(gameLook(1, "Tool")), yieldNone, "still ignored")
	w.look(time.Second, withModel(gameLook(1, "Tool", "Game")), yieldUnload, "a real game beside it")

	w = newYieldWalk(t)
	w.y.ignored = []string{"Tool"}
	w.look(0, withModel(gameLook(1)), yieldNone, "it ended")
	w.look(time.Second, withModel(gameLook(1, "Tool")), yieldUnload, "started again: a new game")

	w = newYieldWalk(t)
	w.y.ignored = []string{"Tool"}
	w.look(0, withModel(gameLook(90, "Tool")), yieldNone, "busy")
	w.look(yieldHotFor, withModel(gameLook(90, "Tool")), yieldUnload, "it keeps the card busy after all")
	if !w.y.game || len(w.y.ignored) != 0 {
		t.Errorf("still ignored, or not known as a game: %+v", w.y)
	}
}

// No model was in memory when the game began: none is loaded when it ends, and none meanwhile.
func TestNoModelBeforeTheGameNoneAfter(t *testing.T) {
	w := newYieldWalk(t)
	in := gameLook(0, "Game")
	w.look(0, in, yieldNone, "nothing loaded and nothing that would load by itself")
	if w.y.yielding {
		t.Fatal("yielding with nothing to give up")
	}
	in.cold = true
	w.look(time.Second, in, yieldNone, "an idle model has nothing to unload")
	if !w.y.yielding || !w.y.game {
		t.Fatalf("a request would load the model into the game's memory: %+v", w.y)
	}
	w.look(time.Second, gameLook(0), yieldNone, "ended")
	w.look(yieldGoneFor, gameLook(0), yieldNone, "nothing to load again")
	if w.y.yielding {
		t.Error("still yielding")
	}
}

// Somebody who loads a model during a game has decided: the wait for the game is over, and it begins anew.
func TestALoadDuringAGame(t *testing.T) {
	w := newYieldWalk(t)
	w.look(0, withModel(gameLook(0, "Game")), yieldUnload, "a game")
	w.y.retryAt = w.now.Add(yieldRetry)
	w.look(time.Second, withModel(gameLook(0, "Game")), yieldNone, "loaded by hand")
	w.look(yieldRetry-2*time.Second, withModel(gameLook(0, "Game")), yieldNone, "no new try yet")
	w.look(time.Second, withModel(gameLook(0, "Game")), yieldUnload, "the next try")
}

// The limits of the plain case, where a program nobody knows keeps the card busy.
func TestBusyCardLimits(t *testing.T) {
	w := newYieldWalk(t)
	w.look(0, withModel(gameLook(yieldHotPct-1)), yieldNone, "just under busy")
	w.look(time.Hour, withModel(gameLook(yieldHotPct)), yieldNone, "busy from now on")
	w.look(yieldHotFor-time.Second, withModel(gameLook(yieldHotPct)), yieldNone, "not long enough")
	w.look(time.Second, withModel(gameLook(yieldHotPct)), yieldUnload, "long enough")
	if w.y.game {
		t.Error("called a game")
	}
	w.y.on = false
	w.look(time.Second, gameLook(90), yieldReload, "switched off")
	w.y.on = true
	w.look(time.Second, withModel(gameLook(90)), yieldNone, "switched on again: nothing is left from before")
	w.look(yieldHotFor-time.Second, withModel(gameLook(90)), yieldNone, "a new stretch")
}

// Which readings of the card count, and when the running programs are looked at.
func TestWhatIsSeenOfTheCard(t *testing.T) {
	n := &Node{llama: &llamaMgr{}}
	n.llama.setYield(true)
	now := time.Now()
	hb := &Heartbeat{GPUUtilPct: []int{5, 40, 7}, VRAMUsedBytes: []uint64{0, 0}, LoadedModel: "m"}
	if in := n.gpuSeen(hb, now); in.pct != 40 || in.known || !in.looked {
		t.Errorf("a card that reads 0 for everything: %+v", in)
	}
	hb.VRAMUsedBytes = []uint64{1, 0}
	if in := n.gpuSeen(hb, now); !in.known {
		t.Errorf("one card can be read: %+v", in)
	}
	hb.LoadedModel = ""
	if in := n.gpuSeen(hb, now); in.looked {
		t.Error("the programs were looked at with no model in the way")
	}
	n.llama.yield.yielding = true
	if in := n.gpuSeen(hb, now); !in.looked {
		t.Error("nobody looks whether the game has ended")
	}
	n.llama.setYield(false)
	if in := n.gpuSeen(hb, now); in.looked {
		t.Error("the programs were looked at with the switch off")
	}
	n.llama.setYield(true)
	hb.GPUUtilPct = nil
	if in := n.gpuSeen(hb, now); in.looked {
		t.Error("the programs were looked at on a machine without a card")
	}
}
