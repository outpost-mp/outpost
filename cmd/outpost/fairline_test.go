package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func yes(string) bool { return true }

// whoGoes has every spot try the node until one gets it, as the waiting calls do when a slot is free.
func whoGoes(t *testing.T, l *fairLine, id string, spots ...*lineSpot) *lineSpot {
	t.Helper()
	for _, s := range slices.Backward(spots) { // the wrong order on purpose
		if s.wants[id] && l.take(s, id, yes) {
			l.leave(s)
			return s
		}
	}
	t.Fatal("nobody took the free node")
	return nil
}

// One person's twelve calls do not go before the others' single ones, and nobody's own calls change order.
func TestFairLineTakesTurns(t *testing.T) {
	var l fairLine
	names := map[*lineSpot]string{}
	var spots []*lineSpot
	add := func(uid string, n int) {
		for i := range n {
			s := l.join(uid)
			l.want(s, []string{"n"})
			names[s] = fmt.Sprint(uid, i+1)
			spots = append(spots, s)
		}
	}
	add("a", 4)
	add("b", 1)
	add("c", 2)
	for i, want := range []int{0, 3, 5, 6, 1, 2, 4} { // a1 a2 a3 a4 b1 c1 c2
		if got := l.place(spots[i]); got != want {
			t.Errorf("%s has %d ahead, want %d", names[spots[i]], got, want)
		}
	}
	var got []string
	for range spots {
		got = append(got, names[whoGoes(t, &l, "n", spots...)])
	}
	if want := "a1 b1 c1 a2 c2 a3 a4"; strings.Join(got, " ") != want {
		t.Errorf("went %v, want %s", got, want)
	}
}

// Only calls that want the same node are in each other's way.
func TestFairLineOnlyBlocksTheSameNode(t *testing.T) {
	var l fairLine
	pinned, any := l.join("a"), l.join("b")
	l.want(pinned, []string{"n1"})
	l.want(any, []string{"n1", "n2"})
	if l.take(any, "n1", yes) {
		t.Error("b took the node a was waiting for first")
	}
	if !l.take(any, "n2", yes) {
		t.Error("b did not get the node nobody else wants")
	}
	if l.blocked(pinned, "n1") || !l.wanted(any, "n1") {
		t.Error("a's node is not a's")
	}
	if l.leave(pinned); l.wanted(any, "n1") {
		t.Error("a left and still wants a node")
	}
}

// A search goes before indexing, whoever had a turn last.
func TestTurnLockSearchBeforeIndexing(t *testing.T) {
	var l turnLock
	ctx := context.Background()
	unlock, err := l.lock(ctx, "a", "n", false)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	var wg sync.WaitGroup
	wait := func(uid string, quick bool) {
		n := l.line.count("n")
		wg.Go(func() {
			free, err := l.lock(ctx, uid, "n", quick)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			got = append(got, uid)
			mu.Unlock()
			free()
		})
		for l.line.count("n") == n {
			time.Sleep(time.Millisecond)
		}
	}
	wait("a", false)
	wait("b", false)
	wait("a?", true)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.lock(gone, "c", "n", false); err == nil {
		t.Error("somebody who left still waited")
	}
	if free, err := l.lock(ctx, "c", "other", false); err != nil {
		t.Error(err)
	} else {
		free()
	}
	unlock()
	wg.Wait()
	if s := strings.Join(got, " "); s != "a? b a" {
		t.Errorf("went %s, want a? b a", s)
	}
}

// Many calls at once on one node: the person with one call is second, however many the other has waiting,
// and a call whose turn is coming does not give up at the end of the normal wait.
func TestAcquireNodeTakesTurns(t *testing.T) {
	c := chatController(t)
	c.conns["n"] = &nodeConn{}
	c.tryReserve("n")
	var mu sync.Mutex
	var got []string
	var wg sync.WaitGroup
	ask := func(uid string, wait time.Duration) {
		n := c.line.count("n")
		wg.Go(func() {
			id, err := c.acquireNodeWhere(asUser(context.Background(), uid), "auto", nil, nil, wait)
			mu.Lock()
			if err != nil {
				got = append(got, uid+": "+err.Error())
				mu.Unlock()
				return
			}
			got = append(got, uid)
			mu.Unlock()
			time.Sleep(250 * time.Millisecond)
			c.releaseNode(id)
		})
		for c.line.count("n") == n {
			time.Sleep(time.Millisecond)
		}
	}
	for range 5 {
		ask("hog", time.Second)
	}
	ask("one", time.Second)
	c.releaseNode("n")
	wg.Wait()
	if s := strings.Join(got, " "); s != "hog one hog hog hog hog" {
		t.Errorf("went %q", s)
	}
}

// When nothing moves the call still gives up after its wait.
func TestAcquireNodeGivesUpWhenNothingMoves(t *testing.T) {
	c := chatController(t)
	c.conns["n"] = &nodeConn{}
	c.tryReserve("n")
	start := time.Now()
	_, err := c.acquireNodeWhere(context.Background(), "auto", nil, nil, 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "every node was busy") {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("gave up after %s", d)
	}
}

// A call behind another that wants the same nodes does not look at them while that one is there, and does as soon as
// it is gone, wants other nodes, or has fallen behind.
func TestFairLineBehind(t *testing.T) {
	var l fairLine
	a, b, c := l.join("a"), l.join("a"), l.join("b")
	if l.behind(b) != nil {
		t.Error("a call that wants nothing is behind somebody")
	}
	l.want(a, []string{"n1", "n2"})
	l.want(b, []string{"n2", "n1"})
	l.want(c, []string{"n1"})
	if l.behind(a) != nil || l.behind(b) != a || l.behind(c) != nil {
		t.Fatal("only the second call wants what the first one wants")
	}
	l.want(a, []string{"n1", "n3"})
	if l.stillBehind(b, a) {
		t.Error("still behind a call that wants other nodes now")
	}
	l.want(a, []string{"n1", "n2"})
	l.want(c, []string{"n1", "n2"})
	if l.behind(c) != b {
		t.Fatal("the nearest call ahead counts")
	}
	if !l.take(a, "n1", yes) { // a turn for person a: b now goes after c
		t.Fatal("the first call did not get a free node")
	}
	if l.stillBehind(b, a) || l.stillBehind(c, b) || l.behind(c) != nil || l.behind(b) != c {
		t.Error("a turn did not change who stands behind whom")
	}
	l.leave(c)
	if l.stillBehind(b, c) {
		t.Error("still behind a call that left")
	}
}

// 300 calls at once on 1,000 nodes, with the heartbeats such a cluster sends. It takes about a second; when every
// waiting call looked at every node each time anything changed, it did not end within a minute.
func TestManyCallsOnManyNodes(t *testing.T) {
	c := chatController(t)
	for i := range 1000 {
		id := fmt.Sprintf("n%04d", i)
		c.nodes[id], c.conns[id], c.lastHB[id] = &NodeRec{ID: id}, &nodeConn{}, &Heartbeat{InferenceRdy: true, LoadedModel: "tiny"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			time.Sleep(10 * time.Millisecond)
			c.nodeWake.fire()
		}
	}()
	var wg sync.WaitGroup
	for range 300 {
		wg.Go(func() {
			id, err := c.acquireModelNode(ctx, "auto", "tiny", time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			time.Sleep(5 * time.Millisecond)
			c.releaseNode(id)
		})
	}
	wg.Wait()
}
