package main

import (
	"slices"
	"strings"
	"testing"
)

func TestPickCopies(t *testing.T) {
	r := newBonRig(t, map[string]string{"a": "big-32b", "b": "big-30b", "c": "mid-14b", "d": "small-4b"})
	c := r.c
	all := c.scoreNodes([]string{"a", "b", "c", "d"})
	writer := scoreOf(all, "a")
	free := []nodeScore{scoreOf(all, "b"), scoreOf(all, "c"), scoreOf(all, "d")}
	pick := func() ([]string, []nodeScore) { return c.pickCopies(writer, free, free) }

	if got, rested := pick(); strings.Join(got, ",") != "b,c" || len(rested) != 0 {
		t.Fatalf("new cluster: %v %v", got, rested)
	}
	if got, _ := c.pickCopies(writer, free, free[2:]); len(got) != 0 {
		t.Errorf("a model two sizes below the writer's writes no copy: %v", got)
	}

	for i := 0; i < copyJudged; i++ {
		c.recordCopy("c", "mid-14b", i == 0)
	}
	got, rested := pick()
	if strings.Join(got, ",") != "b" || len(rested) != 1 || rested[0].ID != "c" {
		t.Fatalf("a node picked once in %d sits out: %v %v", copyJudged, got, rested)
	}

	// It is tried again after missing copyTryAfter chances, and then waits again.
	for i := 0; i < copyTryAfter; i++ {
		c.noteRested(rested, got)
		got, rested = pick()
	}
	if !slices.Contains(got, "c") {
		t.Fatalf("no try after %d missed chances: %v", copyTryAfter, got)
	}
	c.noteRested(rested, got)
	if again, _ := pick(); !slices.Contains(again, "c") {
		t.Errorf("a try given up for other work is still due: %v", again)
	}
	c.copyRan("c")
	if got, _ := pick(); slices.Contains(got, "c") {
		t.Errorf("tried twice in a row: %v", got)
	}

	c.recordCopy("c", "mid-14b", true)
	if got, _ := pick(); !slices.Contains(got, "c") {
		t.Errorf("one picked copy brings it back: %v", got)
	}

	// Also from a record with no pick at all.
	for i := 0; i < copyKeep; i++ {
		c.recordCopy("c", "mid-14b", false)
	}
	c.recordCopy("c", "mid-14b", true)
	if got, _ := pick(); !slices.Contains(got, "c") {
		t.Errorf("one picked copy brings back a node with none before: %v", got)
	}

	for i := 0; i < 2*copyKeep; i++ {
		c.recordCopy("b", "big-30b", false)
	}
	if n := len(c.nodes["b"].Copies.Results); n != copyKeep {
		t.Errorf("kept %d results", n)
	}
	// Another model starts clean.
	c.liveLocked("b").hb.LoadedModel = "other-30b"
	if r := c.copyRecordOf("b", "other-30b"); r.rarelyWins() || r.Results != "" {
		t.Errorf("record of another model: %+v", r)
	}
}

func TestPickJudge(t *testing.T) {
	best := nodeScore{ID: "w", Tier: 3, Speed: 30}
	cands := []*bonCand{{node: "w"}, {node: "x"}}
	free := []nodeScore{best, {ID: "o", Tier: 3, Speed: 20}, {ID: "m", Tier: 2, Speed: 90}}
	if got := pickJudge(best, cands, free); got != "o" {
		t.Errorf("a strong node that wrote nothing judges: %s", got)
	}
	if got := pickJudge(best, cands, []nodeScore{best, free[2]}); got != "w" {
		t.Errorf("a weaker node does not replace a strong writer: %s", got)
	}
	if got := pickJudge(best, cands, []nodeScore{best, {ID: "s", Tier: 3, Speed: 5}}); got != "w" {
		t.Errorf("a much slower node does not replace a fast writer: %s", got)
	}
}
