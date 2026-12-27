package main

import (
	"net/http"
	"net/http/httptest"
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

// A machine that is switched off in the middle of an update comes back on the version it had.
func TestUpdateCutOffByARestartIsShown(t *testing.T) {
	g := newNodeLink(t)
	g.connect("k1", runOf("run1"))
	// Only the link broke: the same run still downloads.
	if u := updateAfter(g, &UpdateStatus{Version: "9.9.9", State: "downloading", Updated: time.Now()}, runOf("run1")); u.State != "downloading" {
		t.Fatalf("after a lost connection: %+v", u)
	}
	u := updateAfter(g, &UpdateStatus{Version: "9.9.9", State: "downloading", Updated: time.Now()}, runOf("run2"))
	if u.State != "failed" || u.Version != "9.9.9" || !strings.Contains(u.Error, "still runs v"+Version) {
		t.Fatalf("after the machine was switched off during the download: %+v", u)
	}
	g.eventually("the history says so", g.hasEvent("n1", "update_failed", "Update to 9.9.9 failed"))
	if n := ownerTold(t, g.c, "update_failed"); !strings.Contains(n.Message, "still runs v"+Version) {
		t.Fatalf("told: %+v", n)
	}
}

// A rollback that did not happen must not turn into "updated" because the node's version is higher than the one asked for.
func TestRefusedRollbackIsNotShownAsDone(t *testing.T) {
	g := newNodeLink(t)
	g.connect("k1", runOf("run1"))
	if u := updateAfter(g, &UpdateStatus{Version: "0.1.0", State: "failed", Error: "refused", Updated: time.Now()}, runOf("run1")); u.State != "failed" || u.Error != "refused" {
		t.Fatalf("a refused rollback after a reconnect: %+v", u)
	}
	if u := updateAfter(g, &UpdateStatus{Version: "0.1.0", State: "sent", Updated: time.Now()}, runOf("run2")); u.State != "failed" || !strings.Contains(u.Error, "still runs v"+Version) {
		t.Fatalf("a rollback cut off by a restart: %+v", u)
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

// An update or rollback that could not be sent leaves the node as it was, not "requested" for ten minutes.
func TestUnsentUpdateIsNotLeftRequested(t *testing.T) {
	g := newNodeLink(t)
	h := runOf("run1")
	h.OS, h.Arch, h.RollbackTo = "linux", "amd64", "0.1.0"
	g.connect("k1", h)
	c := g.c
	c.mu.Lock()
	c.releases = map[string]*Release{"linux-amd64": {Version: "9.9.9", Platform: "linux-amd64", SHA256: "aa", Bytes: 1}}
	before := &UpdateStatus{Version: "9.9.9", State: "failed", Error: "no room", Updated: time.Now()}
	live := c.liveLocked("n1")
	live.update = before
	nc := live.conn
	c.mu.Unlock()
	nc.conn.CloseNow() // the machine has just gone and the controller has not noticed yet
	g.eventually("the handler ends", func(*Controller) bool { return g.ended.Load() == 1 })
	c.mu.Lock()
	c.liveLocked("n1").conn = nc
	c.mu.Unlock()
	if err := c.startNodeUpdate("n1"); err == nil {
		t.Fatal("sent over a closed connection")
	}
	state := func() *UpdateStatus { c.mu.Lock(); defer c.mu.Unlock(); return c.peekLiveLocked("n1").update }
	if u := state(); u != before {
		t.Errorf("after an update that was not sent: %+v", u)
	}
	c.mu.Lock()
	c.liveLocked("n1").conn, c.liveLocked("n1").update = nc, before
	c.mu.Unlock()
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("id", "n1")
	w := httptest.NewRecorder()
	c.handleRollbackNode(w, r)
	if u := state(); w.Code != http.StatusBadGateway || u != before {
		t.Errorf("after a rollback that was not sent: %d %+v", w.Code, u)
	}
}
