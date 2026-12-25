package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAnswerTail(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       bool
	}{
		{"signs", "Well, " + strings.Repeat("@", 2100), true},
		{"a word", strings.Repeat("the ", 600), true},
		{"short of the span", strings.Repeat("the ", 480), false},
		{"a sentence is the model's doing", strings.Repeat("I do not know the answer. ", 200), false},
		{"it found its way again", strings.Repeat("@", 3000) + " and so the answer is 23.", false},
		{"blanks", "{" + strings.Repeat(" ", 3000), false},
		{"a drawing in a code block", "Here:\n```\n" + strings.Repeat("#", 3000), false},
		{"far too much in a code block", "Here:\n```\n" + strings.Repeat("#", 11000), true},
		{"after a code block", "```\nx\n```\n" + strings.Repeat("#", 3000), true},
		{"long, then signs", strings.Repeat("Every line differs from the last. 1234567890. ", 3000) + strings.Repeat("@", 2100), true},
	} {
		var a answerTail
		for s := tc.text; s != ""; { // it comes in pieces
			n := min(7, len(s))
			a.add(s[:n])
			s = s[n:]
		}
		if a.collapsed() != tc.want {
			t.Errorf("%s: %v", tc.name, !tc.want)
		}
	}
}

// askLoaded loads a pool that works and returns it with a way to ask it, as a person or an outside app does, and one
// to change what is wrong with it.
func askLoaded(t *testing.T) (s *startNode, ask func() (string, *ErrInfo), wrong func(mode string), pid func() int) {
	s, ml, _ := poolNode(t, "")
	f := os.Getenv("OUTPOST_FAKE_POOL")
	s.llama.load(ml)
	if _, ready, _, e := s.llama.status(); !ready {
		t.Fatalf("not loaded: %s", e)
	}
	ask = func() (string, *ErrInfo) {
		out, e := s.llama.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil)
		if out == nil {
			return "", e
		}
		return out.Text, e
	}
	wrong = func(mode string) {
		if err := os.WriteFile(f, []byte(mode), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pid = func() int {
		s.llama.mu.Lock()
		defer s.llama.mu.Unlock()
		if s.llama.srv == nil {
			return 0
		}
		return s.llama.srv.cmd.Process.Pid
	}
	return s, ask, wrong, pid
}

func settledAgain(t *testing.T, s *startNode) {
	t.Helper()
	waitFor(t, func() bool { _, ready, _, _ := s.llama.status(); return ready })
}

// A pool that lost its way answered every question with one sign over and over, until somebody loaded it again.
func TestPoolThatCollapsedIsLoadedAgain(t *testing.T) {
	s, ask, wrong, pid := askLoaded(t)
	before := pid()
	wrong("lost")
	if said, e := ask(); e != nil || !strings.HasSuffix(said, "@ @ ") {
		t.Fatalf("the stand-in answered %.40q %v", said, e)
	}
	if said, e := ask(); e != nil || said != "hello" { // it waits, and nobody else gets such an answer
		t.Errorf("the next question got in before the pool was looked at: %.40q %v", said, e)
	}
	if pid() == before {
		t.Error("the same server goes on")
	}
	if said, e := ask(); e != nil || said != "hello" {
		t.Errorf("after it: %.40q %v", said, e)
	}
	s.Node.mu.Lock()
	n, why := s.crashes, s.lastCrash
	s.Node.mu.Unlock()
	if n != 1 || !strings.Contains(why, "endless repeats") {
		t.Errorf("the history has %d: %q", n, why)
	}

	// Not again at once: a second time so soon it is the model.
	before = pid()
	wrong("lost")
	for range 3 {
		if _, e := ask(); e != nil {
			t.Fatal(e)
		}
	}
	if pid() != before {
		t.Error("loaded again twice in a row")
	}
}

// Answers in repeats from a pool that answers the node's own questions are the model's doing: nothing is loaded again.
// The second in a row brings the question with a long text, which finds a pool that only fails with those.
func TestPoolIsLeftWhenOnlyTheModelRepeats(t *testing.T) {
	s, ask, wrong, pid := askLoaded(t)
	before := pid()
	wrong("loops")
	for range 4 {
		if _, e := ask(); e != nil {
			t.Fatal(e)
		}
		settledAgain(t, s)
	}
	if pid() != before {
		t.Fatal("loaded again although the pool answers")
	}
	wrong("")
	if _, e := ask(); e != nil { // a sound one: the count starts again
		t.Fatal(e)
	}
	was := poolSlow
	poolSlow = 0 // a slow pool gets the shorter text here too
	t.Cleanup(func() { poolSlow = was })
	wrong("lost long")
	for range 2 {
		if _, e := ask(); e != nil {
			t.Fatal(e)
		}
		settledAgain(t, s)
	}
	if pid() == before {
		t.Error("a pool that fails with long texts was left")
	}
	b, _ := os.ReadFile(os.Getenv("OUTPOST_FAKE_POOL") + ".asked")
	sizes := strings.Fields(string(b))
	if last, _ := strconv.Atoi(sizes[len(sizes)-1]); last < 1000 || last > 6000 {
		t.Errorf("the question with a long text had %d bytes on a slow pool", last)
	}

	// It breaks again during the pause after that: nothing is counted then, and the pool is looked at once it is over.
	before = pid()
	wrong("lost long")
	for range 3 {
		if _, e := ask(); e != nil {
			t.Fatal(e)
		}
	}
	s.llama.mu.Lock()
	s.llama.reloadedAt = time.Now().Add(-time.Hour)
	s.llama.mu.Unlock()
	for range 2 {
		if _, e := ask(); e != nil {
			t.Fatal(e)
		}
		settledAgain(t, s)
	}
	if pid() == before {
		t.Error("left broken after the pause")
	}
}

// A model that still repeats itself right after it was loaded again is the cause: it is not loaded again and again, also
// when the load took longer than the pause between two.
func TestModelThatAlwaysRepeatsIsLoadedAgainOnce(t *testing.T) {
	s, ask, wrong, pid := askLoaded(t)
	was := collapseEvery
	collapseEvery = 0
	t.Cleanup(func() { collapseEvery = was })
	before := pid()
	wrong("always")
	if _, e := ask(); e != nil {
		t.Fatal(e)
	}
	settledAgain(t, s)
	after := pid()
	if after == before {
		t.Fatal("not loaded again at all")
	}
	for range 4 {
		if _, e := ask(); e != nil {
			t.Fatal(e)
		}
		settledAgain(t, s)
	}
	if pid() != after {
		t.Error("loaded again although that did not help")
	}
}

func TestOnlyRepeats(t *testing.T) {
	for said, want := range map[string]bool{
		"OK": false, "": false, strings.Repeat("OK\n", 24): false, strings.Repeat("ok. ", 12): false,
		strings.Repeat("token ", 20): true, strings.Repeat("@", 48): true, strings.Repeat("@\n", 24): true, "OK, " + strings.Repeat("the ", 40): true,
		strings.Repeat("understanding! ", 16): true, strings.Repeat("我不知道吗", 16): true,
	} {
		if onlyRepeats(said, "OK") != want {
			t.Errorf("%.30q: %v", said, !want)
		}
	}
}

// An unload while the pool is being looked at wins, and a model on this node alone is not looked at.
func TestCollapseCheckGivesWay(t *testing.T) {
	s, ask, wrong, _ := askLoaded(t)
	wrong("lost")
	if _, e := ask(); e != nil {
		t.Fatal(e)
	}
	s.llama.stop()
	time.Sleep(2500 * time.Millisecond) // a server that ended by itself is started again after two seconds
	if m, ready, _, _ := s.llama.status(); m != "" || ready {
		t.Errorf("after the unload the node has %q, ready %v", m, ready)
	}

	s, ml, _ := poolNode(t, "loops")
	ml.RPCPeers = nil
	s.llama.load(ml)
	for range 3 {
		if out, e := s.llama.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil); e != nil || len(out.Text) < 3000 {
			t.Fatalf("%v", e)
		}
	}
	if _, ready, _, _ := s.llama.status(); !ready || s.crashes != 0 {
		t.Error("a model on one node was looked at")
	}
}
