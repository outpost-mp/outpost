package main

// Waiting for a model, in turn. A node answers one call at a time (or as many as it has parallel slots), and with
// several people at work most calls wait for one. They used to wait without any order: every freed slot went to
// whichever waiting call looked first, so somebody could be passed over until the call gave up, one person with a
// dozen requests got nearly every slot, and a task, which looked less often than a chat, could wait for good.
//
// Now everything that waits for a slot stands in one line per controller (Controller.line), and people take turns:
//   - the person whose last turn is longest ago goes first, however many calls the others have waiting;
//   - one person's own calls go in the order they came;
//   - a call says which nodes it would take, and only calls that want the same node are in each other's way. A node
//     that nobody ahead wants is taken at once.
//
// Pinned nodes, models, images and the like all fit in that: they only change which nodes a call wants. Benchmarks
// do not stand in line, because they only start on a node nobody uses.

import (
	"context"
	"hash/maphash"
	"slices"
	"sync"
	"time"
)

// fairLine is the line. The zero value is ready to use. Its lock is taken before c.mu (take calls tryReserve), so
// nothing here may be called with c.mu held.
type fairLine struct {
	mu   sync.Mutex
	seq  int64            // counts arrivals and turns
	turn map[string]int64 // person -> when they last had a turn
	in   []*lineSpot
}

// lineSpot is one waiting call. Everything in it is guarded by the line's lock.
type lineSpot struct {
	uid   string
	quick bool            // goes before everything that is not: a search somebody is watching, against indexing
	at    int64           // arrival, by fairLine.seq
	wants map[string]bool // the nodes it would take right now
	mark  uint64          // the same for two calls that want the same nodes, so that comparing them is cheap
	gone  bool            // it left the line
	moved time.Time       // when it came, or when a node it wants last went to somebody
}

func (l *fairLine) join(uid string) *lineSpot { return l.enter(uid, false) }

func (l *fairLine) enter(uid string, quick bool) *lineSpot {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	s := &lineSpot{uid: ownerID(uid), quick: quick, at: l.seq, moved: time.Now()}
	l.in = append(l.in, s)
	return s
}

// leave takes s out of the line and says whether others still wait (they may look again then).
func (l *fairLine) leave(s *lineSpot) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	s.gone = true
	l.in = slices.DeleteFunc(l.in, func(o *lineSpot) bool { return o == s })
	return len(l.in) > 0
}

var wantSeed = maphash.MakeSeed()

// want sets the nodes s would take now. A call must not name a free node it then leaves alone: it would keep others off it.
func (l *fairLine) want(s *lineSpot, ids []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s.wants, s.mark = make(map[string]bool, len(ids)), 0
	for _, id := range ids {
		if !s.wants[id] {
			s.wants[id] = true
			s.mark += maphash.String(wantSeed, id) // a sum, so the order does not matter
		}
	}
}

// aheadLocked says whether a goes before b.
func (l *fairLine) aheadLocked(a, b *lineSpot) bool {
	if a.quick != b.quick {
		return a.quick
	}
	if ta, tb := l.turn[a.uid], l.turn[b.uid]; ta != tb {
		return ta < tb
	}
	return a.at < b.at
}

func (l *fairLine) blockedLocked(s *lineSpot, id string) bool {
	return slices.ContainsFunc(l.in, func(o *lineSpot) bool { return o != s && o.wants[id] && l.aheadLocked(o, s) })
}

// blocked says whether somebody ahead of s wants the node.
func (l *fairLine) blocked(s *lineSpot, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.blockedLocked(s, id)
}

// wanted says whether anybody but s wants the node.
func (l *fairLine) wanted(s *lineSpot, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.in, func(o *lineSpot) bool { return o != s && o.wants[id] })
}

// wantedByOthers says whether another person's call wants the node.
func (l *fairLine) wantedByOthers(s *lineSpot, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(l.in, func(o *lineSpot) bool { return o.uid != s.uid && o.wants[id] })
}

// count is how many waiting calls want the node.
func (l *fairLine) count(id string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, o := range l.in {
		if o.wants[id] {
			n++
		}
	}
	return n
}

// take gives the node to s if nobody ahead wants it and try gets it. That was a turn: s wants nothing until it says so
// again, and then stands behind the others.
func (l *fairLine) take(s *lineSpot, id string, try func(id string) bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blockedLocked(s, id) || !try(id) {
		return false
	}
	l.seq++
	if l.turn == nil {
		l.turn = map[string]int64{}
	}
	l.turn[s.uid], s.at, s.wants = l.seq, l.seq, nil
	now := time.Now()
	for _, o := range l.in {
		if o.wants[id] {
			o.moved = now
		}
	}
	return true
}

// behind is the nearest call ahead of s that wants the same nodes as s, or nil. While it stands there wanting them, s
// can get none of them, so s need not look at each node to find that out (stillBehind).
func (l *fairLine) behind(s *lineSpot) *lineSpot {
	l.mu.Lock()
	defer l.mu.Unlock()
	var near *lineSpot
	for _, o := range l.in {
		if o != s && l.inWayLocked(o, s) && (near == nil || l.aheadLocked(near, o)) {
			near = o
		}
	}
	return near
}

// stillBehind says whether o, from behind, still stands in the way of s at every node.
func (l *fairLine) stillBehind(s, o *lineSpot) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inWayLocked(o, s)
}

func (l *fairLine) inWayLocked(o, s *lineSpot) bool {
	return !o.gone && len(s.wants) > 0 && len(o.wants) == len(s.wants) && o.mark == s.mark && l.aheadLocked(o, s)
}

func (l *fairLine) movedAt(s *lineSpot) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return s.moved
}

// place is how many waiting calls get a node s wants before s does, if nobody new comes: with turns, somebody else's
// second call only counts when s is not its person's first.
func (l *fairLine) place(s *lineSpot) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	rival := func(o *lineSpot) bool {
		for id := range s.wants {
			if o.wants[id] {
				return true
			}
		}
		return false
	}
	own := 0 // this person's own calls ahead
	others := map[string]int{}
	first := map[string]*lineSpot{}
	for _, o := range l.in {
		switch {
		case o == s || !rival(o):
		case o.uid != s.uid:
			others[o.uid]++
			if f := first[o.uid]; f == nil || l.aheadLocked(o, f) {
				first[o.uid] = o
			}
		case l.aheadLocked(o, s):
			own++
		}
	}
	n := own
	for uid, k := range others {
		turns := own // one turn of theirs before each later one of mine
		if l.aheadLocked(first[uid], s) {
			turns++
		}
		n += min(k, turns)
	}
	return n
}

// lineLongest is the longest a call waits in line when it gives up after wait without the line moving. While the
// line moves its turn is coming, so giving up would only send the person to the back of it.
func lineLongest(wait time.Duration) time.Duration { return 4 * wait }

// ---- the line for model slots ----

// takeSlot reserves the node for s when it is its turn.
func (c *Controller) takeSlot(s *lineSpot, id string) bool {
	if !c.line.take(s, id, c.tryReserve) {
		return false
	}
	c.nodeWake.fire() // the others may have been waiting for s to choose
	return true
}

func (c *Controller) leaveLine(s *lineSpot) {
	if c.line.leave(s) {
		c.nodeWake.fire()
	}
}

// inTurn leaves out the nodes somebody ahead of s is waiting for.
func (c *Controller) inTurn(s *lineSpot, ns []nodeScore) []nodeScore {
	return slices.DeleteFunc(slices.Clone(ns), func(n nodeScore) bool { return c.line.blocked(s, n.ID) })
}

// wantReviewer has s wait for the nodes that may review the writer's work.
func (c *Controller) wantReviewer(s *lineSpot, writer nodeScore, all []nodeScore, skip string) {
	var ids []string
	for _, n := range all {
		if n.ID != skip && pickReviewer(writer, []nodeScore{n}) != "" {
			ids = append(ids, n.ID)
		}
	}
	c.line.want(s, ids)
}

// ---- one at a time ----

// turnLock is a lock per key that people get in turn, instead of in whatever order they ask. The zero value is ready to use.
type turnLock struct {
	line fairLine
	wake wakeup
	mu   sync.Mutex
	held map[string]bool
}

// lock waits for the caller's turn at key, or for ctx to end. Call the function it returns to let go.
func (l *turnLock) lock(ctx context.Context, uid, key string, quick bool) (func(), error) {
	s := l.line.enter(uid, quick)
	defer func() {
		if l.line.leave(s) {
			l.wake.fire()
		}
	}()
	l.line.want(s, []string{key})
	try := func(string) bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.held[key] {
			return false
		}
		if l.held == nil {
			l.held = map[string]bool{}
		}
		l.held[key] = true
		return true
	}
	for {
		woke := l.wake.wait()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if l.line.take(s, key, try) {
			return func() {
				l.mu.Lock()
				delete(l.held, key)
				l.mu.Unlock()
				l.wake.fire()
			}, nil
		}
		select {
		case <-ctx.Done():
		case <-woke:
		}
	}
}

// ---- whose call it is ----

type lineUserKey struct{}

// asUser marks work in the background as this person's, for the line.
func asUser(ctx context.Context, uid string) context.Context {
	return context.WithValue(ctx, lineUserKey{}, ownerID(uid))
}

// lineUser is the person a call is made for: the one asUser names, else the one who sent the request, else the admin.
func lineUser(ctx context.Context) string {
	if uid, _ := ctx.Value(lineUserKey{}).(string); uid != "" {
		return uid
	}
	if u, _ := ctx.Value(userKey{}).(*User); u != nil {
		return u.ID
	}
	return adminID
}

type linePlaceKey struct{}

// withLinePlace has tell called with the number of calls ahead whenever it changes while a call made with ctx waits in line.
func withLinePlace(ctx context.Context, tell func(ahead int)) context.Context {
	return context.WithValue(ctx, linePlaceKey{}, tell)
}

func linePlaceFrom(ctx context.Context) func(int) {
	if f, _ := ctx.Value(linePlaceKey{}).(func(int)); f != nil {
		return f
	}
	return func(int) {}
}
