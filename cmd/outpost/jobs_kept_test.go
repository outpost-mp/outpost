package main

import (
	"fmt"
	"strings"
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

// The state holds the cluster's newest 50 jobs; a node that had none of those still shows its own newest.
func TestStateHasTheNewestJobsOfAQuietNode(t *testing.T) {
	c := &Controller{jobs: map[string]*JobRec{}, nodes: map[string]*NodeRec{"busy": {ID: "busy"}, "quiet": {ID: "quiet"}, "some": {ID: "some"}}}
	add := func(node string, n int) {
		for i := range n {
			c.addJobLocked(&JobRec{ID: fmt.Sprint(node, i), NodeID: node, Status: "succeeded"})
		}
	}
	add("quiet", 9)
	add("gone", 3) // a node that was removed
	add("some", 5)
	add("busy", 30)
	for i := range 2 {
		c.addJobLocked(&JobRec{ID: fmt.Sprint("late", i), NodeID: "some", Status: "succeeded"})
	}
	add("busy2", 18)
	newest, older := c.jobsViewLocked()
	if len(newest) != 50 || newest[0].ID != "busy217" || newest[49].ID != "busy0" {
		t.Fatalf("%d newest jobs, %v to %v", len(newest), newest[0].ID, newest[len(newest)-1].ID)
	}
	var got []string
	for _, j := range older {
		got = append(got, j.ID)
	}
	if want := "some4 some3 some2 some1 quiet8 quiet7 quiet6 quiet5 quiet4 quiet3"; strings.Join(got, " ") != want {
		t.Errorf("older jobs: %v\nwant %s", got, want)
	}
}
