package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestParseRerank(t *testing.T) {
	got, err := parseRerank([]byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":-2.5}]}`), 2)
	if err != nil || got[0] != -2.5 || got[1] != 0.9 {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{
		`not json`,
		`{"results":[{"index":0,"relevance_score":1}]}`,
		`{"results":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":2}]}`,
		`{"results":[{"index":0,"relevance_score":1},{"index":5,"relevance_score":2}]}`,
		`{"results":[{"index":0,"relevance_score":1},{"index":1}]}`,
	} {
		if _, err := parseRerank([]byte(bad), 2); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestRerankServerArgs(t *testing.T) {
	a := rerankServerArgs("/m.gguf", 9000, "qwen3-reranker")
	for _, want := range []string{"--reranking", "-np", "-ngl"} {
		if !slices.Contains(a, want) {
			t.Errorf("missing %s in %v", want, a)
		}
	}
	if i := slices.Index(a, "-ngl"); a[i+1] != "0" {
		t.Errorf("reranker must run on the CPU: %v", a)
	}
}

func TestIsRerankName(t *testing.T) {
	if !isRerankName("Qwen3-Reranker-0.6B-Q8_0") || isRerankName("qwen3-8b") {
		t.Fatal("name detection")
	}
	if !isAuxName("qwen3-reranker-0.6b-q8") {
		t.Fatal("a reranker is an auxiliary model, hidden from chat lists")
	}
}

func TestClipRunes(t *testing.T) {
	if clipRunes("héllo wörld", 5) != "héllo" || clipRunes("ab", 5) != "ab" {
		t.Fatal("clip")
	}
}

// Without a reranker model the search order must stand and the call must not panic.
func TestRerankHitsFallsBack(t *testing.T) {
	c := &Controller{models: map[string]*ModelRec{}}
	if c.rerankAvailable() {
		t.Fatal("no model, nothing available")
	}
	mk := func(t string) hitView {
		var h hitView
		h.Text = t
		return h
	}
	hits := []hitView{mk("a"), mk("b"), mk("c")}
	out, ok := c.rerankHits(context.Background(), "q", hits, 2)
	if ok || len(out) != 2 || out[0].Text != "a" || out[1].Text != "b" {
		t.Fatalf("ok=%v out=%v", ok, out)
	}
}

func TestRerankCooldown(t *testing.T) {
	rerankCoolUntil.Store(0)
	rerankCoolDown()
	defer rerankCoolUntil.Store(0)
	c := &Controller{models: map[string]*ModelRec{}}
	if !rerankCooling() || c.rerankAvailable() {
		t.Fatal("cooldown not applied")
	}
}

// A small server stops after five minutes without a request. The pause after a slow search was longer than that, so on a node
// that takes a while to load the model every try found it cold again. A node that is slow while warm still gets the long pause.
func TestRerankPauseAfterASlowSearch(t *testing.T) {
	reset := func() { rerankCoolUntil.Store(0); rerankSlowAt.Store(0) }
	reset()
	defer reset()
	left := func() time.Duration { return time.Duration(rerankCoolUntil.Load() - monoNow()) }
	slow := fmt.Errorf("scores: %w", context.DeadlineExceeded)

	rerankFailed(slow)
	if d := left(); d <= 0 || d >= embedIdle {
		t.Fatalf("after one slow search the pause is %s: the server is gone after %s", d, embedIdle)
	}
	rerankFailed(slow) // a search that ran beside it
	if d := left(); d >= embedIdle {
		t.Fatalf("two searches at once count as two in a row: the pause is %s", d)
	}
	rerankCoolUntil.Store(0) // the pause is over
	rerankFailed(slow)
	if d := left(); d < rerankCooldown-time.Minute {
		t.Errorf("slow again with the model loaded: the pause is %s", d)
	}
	rerankCoolUntil.Store(0)
	rerankSlowAt.Store(monoNow() - int64(embedIdle) - 1) // the server has stopped since
	rerankFailed(slow)
	if d := left(); d >= embedIdle {
		t.Errorf("slow with a server that had stopped: the pause is %s", d)
	}
	reset()
	rerankFailed(errors.New("no such model"))
	if d := left(); d < rerankCooldown-time.Minute {
		t.Errorf("after a failure the pause is %s", d)
	}
}
