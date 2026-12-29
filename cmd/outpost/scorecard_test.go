package main

import (
	"strings"
	"testing"
)

func TestScorecardCountsOnce(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	tk := &Task{ID: "t1", dir: t.TempDir(), Plan: &Plan{Language: "Go"}, TestStatus: "passed",
		Subtasks: []*SubtaskState{
			{ID: "s1", Status: "done", Model: "qwen", Attempts: 1},
			{ID: "s2", Status: "done", Model: "qwen", Attempts: 3},
			{ID: "s3", Status: "done", Model: "qwen", Attempts: 1, ReviewFix: true},
			{ID: "s4", Status: "done", ByPlanner: true, Model: "x"},
		}}
	c.recordScorecard(tk)
	c.recordScorecard(tk) // a follow-up round must not count them again
	rows := c.cardLog().list()
	if len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
	r := rows[0]
	if r.Model != "qwen" || r.Language != "go" || r.Subtasks != 3 || r.Clean != 1 || r.Retries != 2 || r.ReviewFix != 1 {
		t.Fatalf("row: %+v", r)
	}
}

func TestScorecardNoCleanWhenTestsNeededFixes(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	tk := &Task{ID: "t1", dir: t.TempDir(), Plan: &Plan{Language: "go"}, FixRounds: 2,
		Subtasks: []*SubtaskState{{ID: "s1", Status: "done", Model: "m", Attempts: 1}}}
	c.recordScorecard(tk)
	if r := c.cardLog().list()[0]; r.Clean != 0 {
		t.Fatalf("a task that needed fix rounds has no clean subtasks: %+v", r)
	}
}

func TestCleanRatesThresholdAndLanguage(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	sc := c.cardLog()
	sc.rows["m\x00go"] = &scoreRow{Model: "m", Language: "go", Subtasks: 20, Clean: 10}
	sc.rows["few\x00go"] = &scoreRow{Model: "few", Language: "go", Subtasks: 19, Clean: 19}
	got := c.cleanRates([]string{"m", "few", "none"}, " Go ")
	if len(got) != 1 || got["m"].Clean != 10 {
		t.Fatalf("got %+v", got)
	}
	if len(c.cleanRates([]string{"m"}, "python")) != 0 || len(c.cleanRates([]string{"m"}, "")) != 0 {
		t.Fatal("another or unknown language must give no rates")
	}
}

// The log line names the machines, not their ids.
func TestScorecardNoteNamesTheNodes(t *testing.T) {
	names := map[string]string{"nd_1": "alpha", "nd_2": "beta"}
	got := scorecardNote("t5", nodeScore{ID: "nd_1", Model: "m1", CleanN: scoreMinSubtasks, Clean: 0.5}, nodeScore{ID: "nd_2", Model: "m2"}, "python",
		func(id string) string { return names[id] })
	if !strings.Contains(got, "went to alpha (m1, clean on 50%") || !strings.Contains(got, "instead of beta (m2, no scorecard") || strings.Contains(got, "nd_") {
		t.Error(got)
	}
}
