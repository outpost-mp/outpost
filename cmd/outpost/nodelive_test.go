package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// restartsAsked counts the nodes a restart was asked of and has not come back yet.
func restartsAsked(c *Controller) int {
	n := 0
	for _, lv := range c.lives {
		if !lv.restarts.IsZero() {
			n++
		}
	}
	return n
}

// clearPoolStale forgets every "a pooled node or helper came back" mark, as the pool keeper does when it starts.
func clearPoolStale(c *Controller) {
	for _, lv := range c.lives {
		lv.poolStale = time.Time{}
	}
}

// clearCooldowns ends every node's rest after a failed job, as tests do between cases.
func clearCooldowns(c *Controller) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, lv := range c.lives {
		lv.cooldown = time.Time{}
	}
}

// peekLiveLocked hands out an empty record for a node that has none, and nothing keeps it. So the only thing to
// write through it is "clear this fact"; anything else would be lost without a word.
func TestNothingIsSetThroughPeek(t *testing.T) {
	set := regexp.MustCompile(`peekLiveLocked\([^)]*\)\.\w+ (=|\+=|-=) (.*)`)
	kept := regexp.MustCompile(`peekLiveLocked\([^)]*\)(\.setSkew\(|\s*$)`) // set through a method, or kept in a variable to set later
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 400 {
		t.Fatalf("read %d files (%v); the test is not reading the package", len(files), err)
	}
	for _, f := range files {
		if f == "nodelive_test.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := set.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[2], "time.Time{}") {
				t.Errorf("%s:%d sets a fact through peekLiveLocked, which may be an empty record nothing keeps: use liveLocked", f, i+1)
			}
			if kept.MatchString(line) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
				t.Errorf("%s:%d keeps or sets the record from peekLiveLocked: read one fact from it in place, or use liveLocked", f, i+1)
			}
		}
	}
}

func TestLiveRecords(t *testing.T) {
	c := &Controller{}
	if !c.peekLiveLocked("n").cooldown.IsZero() || len(c.lives) != 0 {
		t.Fatalf("a look at a node made a record: %v", c.lives)
	}
	c.peekLiveLocked("n").cooldown = time.Time{} // clearing what is not there keeps nothing either
	if len(c.lives) != 0 {
		t.Fatalf("clearing a fact made a record: %v", c.lives)
	}
	until := time.Now().Add(time.Minute)
	c.liveLocked("n").cooldown = until
	c.liveLocked("n").setSkew(0)
	if got := c.peekLiveLocked("n").cooldown; !got.Equal(until) {
		t.Errorf("cooldown read back as %v", got)
	}
	if s, ok := c.peekLiveLocked("n").skew(); s != 0 || !ok {
		t.Errorf("a clock that is exactly right must still count as known: %v, %v", s, ok)
	}
	if _, ok := c.peekLiveLocked("other").skew(); ok {
		t.Error("a node that never reported has no known clock")
	}
}
