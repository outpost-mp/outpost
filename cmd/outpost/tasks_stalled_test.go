package main

import (
	"testing"
	"time"
)

// stalledRig makes a controller and one task that is running, the way the other
// task tests do: a bare Controller with a tasks map and a temp dir per task.
func stalledRig(t *testing.T) (*Controller, *Task) {
	t.Helper()
	c := &Controller{tasks: map[string]*Task{}, dataDir: t.TempDir()}
	tk := &Task{
		ID:      "task-" + t.Name(),
		dir:     t.TempDir(),
		Status:  "testing",
		Created: time.Now(),
	}
	c.tasks[tk.ID] = tk
	return c, tk
}

// A test run that is still within the project's test time keeps the task from
// being marked stalled; past that limit it is marked.
func TestStalledTestRunWaitsForItsLimit(t *testing.T) {
	c, tk := stalledRig(t)
	now := time.Now()
	done := tk.testUnderWay(30 * time.Minute)
	defer done()

	if n := c.checkStalled(now.Add(20 * time.Minute)); n != 0 || tk.Stalled {
		t.Fatalf("a test run within its 30 minute limit was marked stalled: marked=%d stalled=%v", n, tk.Stalled)
	}
	if n := c.checkStalled(now.Add(30*time.Minute + testStallGrace/2)); n != 0 {
		t.Fatal("a run that ended at its limit and is about to report was marked stalled")
	}
	if n := c.checkStalled(now.Add(32 * time.Minute)); n != 1 || !tk.Stalled {
		t.Fatalf("a test run past its 30 minute limit was not marked stalled: marked=%d stalled=%v", n, tk.Stalled)
	}
}

// The end of a test run is a sign of life, so a task whose run just finished is
// not marked for 15 minutes even if it was created an hour ago.
func TestStalledTestRunEndIsASignOfLife(t *testing.T) {
	c, tk := stalledRig(t)
	tk.Created = time.Now().Add(-time.Hour)
	done := tk.testUnderWay(30 * time.Minute)
	done()

	if n := c.checkStalled(time.Now().Add(10 * time.Minute)); n != 0 || tk.Stalled {
		t.Fatalf("a task whose test run just ended was marked stalled: marked=%d stalled=%v", n, tk.Stalled)
	}
	if n := c.checkStalled(time.Now().Add(16 * time.Minute)); n != 1 || !tk.Stalled {
		t.Fatalf("a task silent for 16 minutes after its test run was not marked stalled: marked=%d stalled=%v", n, tk.Stalled)
	}
}

// A task that is silent for any other reason is still marked after 15 minutes.
func TestStalledSilentTaskMarkedAfter15Minutes(t *testing.T) {
	c, tk := stalledRig(t)
	now := time.Now()

	if n := c.checkStalled(now.Add(14 * time.Minute)); n != 0 || tk.Stalled {
		t.Fatalf("a task silent for 14 minutes was marked stalled: marked=%d stalled=%v", n, tk.Stalled)
	}
	if n := c.checkStalled(now.Add(16 * time.Minute)); n != 1 || !tk.Stalled {
		t.Fatalf("a task silent for 16 minutes was not marked stalled: marked=%d stalled=%v", n, tk.Stalled)
	}
}

// Two test runs at once: the task waits for the longer of their limits.
func TestStalledTwoTestRunsWithDifferentLimits(t *testing.T) {
	c, tk := stalledRig(t)
	now := time.Now()
	done1 := tk.testUnderWay(10 * time.Minute)
	done2 := tk.testUnderWay(40 * time.Minute)
	defer done1()
	defer done2()

	if n := c.checkStalled(now.Add(20 * time.Minute)); n != 0 || tk.Stalled {
		t.Fatalf("a task with a 40 minute test run under way was marked stalled: marked=%d stalled=%v", n, tk.Stalled)
	}
}

// The stall text gives the real number of minutes.
func TestStalledTextGivesRealMinutes(t *testing.T) {
	for _, tc := range []struct {
		quiet time.Duration
		want  string
	}{
		{31*time.Minute + 5*time.Second, "No progress for 31 minutes."},
		{taskStallAfter, "No progress for 15 minutes."},
	} {
		if got := stalledText(tc.quiet); got != tc.want {
			t.Errorf("stalledText(%s) = %q, want %q", tc.quiet, got, tc.want)
		}
	}
}
