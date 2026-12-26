package main

import (
	"strings"
	"testing"
	"time"
)

// updateAfter is what the Updates page shows for n1 once the node said h with an update in the state u.
func updateAfter(g *nodeLink, u *UpdateStatus, h Hello) UpdateStatus {
	g.t.Helper()
	g.c.mu.Lock()
	g.c.liveLocked("n1").update = u
	g.c.mu.Unlock()
	g.connect("k1", h)
	g.c.mu.Lock()
	defer g.c.mu.Unlock()
	return *g.c.peekLiveLocked("n1").update
}

func runOf(id string) Hello {
	h := helloNow()
	h.RunID = id
	return h
}

// A rollback that did not happen must not turn into "updated" because the node's version is higher than the one asked for.
func TestRefusedRollbackIsNotShownAsDone(t *testing.T) {
	g := newNodeLink(t)
	g.connect("k1", runOf("run1"))
	if u := updateAfter(g, &UpdateStatus{Version: "0.1.0", State: "failed", Error: "refused", Updated: time.Now()}, runOf("run1")); u.State != "failed" || u.Error != "refused" {
		t.Fatalf("a refused rollback after a reconnect: %+v", u)
	}
	h := runOf("run3")
	h.AgentVersion = "0.1.0"
	if u := updateAfter(g, &UpdateStatus{Version: "0.1.0", State: "restarting", Updated: time.Now()}, h); u.State != "done" || u.Version != "0.1.0" {
		t.Fatalf("a rollback that worked: %+v", u)
	}
}

// A node says in every hello of its run that it went back from a version. Only the first one is news.
func TestFailedTrialIsReportedOnce(t *testing.T) {
	g := newNodeLink(t)
	h := runOf("run1")
	h.TrialFailed = Version + "\nOutpost " + Version + " could not connect"
	g.connect("k1", h)
	g.c.mu.Lock()
	if g.c.settings.GitHubHoldVersion != Version {
		t.Errorf("hold %q", g.c.settings.GitHubHoldVersion)
	}
	g.c.settings.GitHubHoldVersion = "" // the owner lifts the hold and presses Update again
	g.c.liveLocked("n1").updateTold = time.Time{}
	g.c.mu.Unlock()
	u := updateAfter(g, &UpdateStatus{Version: "9.9.9", State: "downloading", Updated: time.Now()}, h)
	g.c.mu.Lock()
	hold, told := g.c.settings.GitHubHoldVersion, g.c.peekLiveLocked("n1").updateTold
	g.c.mu.Unlock()
	if u.State != "downloading" || hold != "" || !told.IsZero() {
		t.Fatalf("the old report counted again after a reconnect: %+v, hold %q, told again %v", u, hold, !told.IsZero())
	}
	// A restarted controller has no update state: it shows the reason again.
	g.c.mu.Lock()
	g.c.liveLocked("n1").update = nil
	g.c.mu.Unlock()
	g.connect("k1", h)
	g.c.mu.Lock()
	defer g.c.mu.Unlock()
	if u := g.c.peekLiveLocked("n1").update; u == nil || u.State != "failed" || g.c.settings.GitHubHoldVersion != "" {
		t.Fatalf("after a controller restart: %+v, hold %q", u, g.c.settings.GitHubHoldVersion)
	}
}
