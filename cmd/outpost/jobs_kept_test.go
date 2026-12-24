package main

import (
	"fmt"
	"testing"
)

// One command that never ends must not keep the hundreds of finished ones after it in memory.
func TestFinishedJobsGoWhileAnOldOneRuns(t *testing.T) {
	c := &Controller{jobs: map[string]*JobRec{}}
	c.addJobLocked(&JobRec{ID: "long", Status: "running"})
	for i := range 3 * maxJobsKept {
		c.addJobLocked(&JobRec{ID: fmt.Sprint(i), Status: "succeeded"})
	}
	if len(c.jobs) != maxJobsKept || len(c.jobOrder) != maxJobsKept {
		t.Fatalf("%d jobs and %d in order, want %d", len(c.jobs), len(c.jobOrder), maxJobsKept)
	}
	if c.jobs["long"] == nil || c.jobs[fmt.Sprint(3*maxJobsKept-1)] == nil {
		t.Fatal("the running job or the newest one was dropped")
	}
}

// The file counts of folders that are no longer asked about are dropped.
func TestOldFileCountsGo(t *testing.T) {
	repoCounts.mu.Lock()
	for i := range 500 {
		repoCounts.m[fmt.Sprint("gone", i)] = repoCount{}
	}
	repoCounts.mu.Unlock()
	countRepoFiles(t.TempDir())
	repoCounts.mu.Lock()
	defer repoCounts.mu.Unlock()
	if _, ok := repoCounts.m["gone0"]; ok || len(repoCounts.m) > 200 {
		t.Fatalf("%d counts kept", len(repoCounts.m))
	}
}
