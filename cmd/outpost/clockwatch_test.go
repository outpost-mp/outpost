package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"outpost/transfer"
)

// testClock is a clock on the wall, a program's own seconds and a machine's uptime that move as told.
type testClock struct {
	now      time.Time
	mono, up time.Duration
}

func (k *testClock) pass(d time.Duration)  { k.now, k.mono, k.up = k.now.Add(d), k.mono+d, k.up+d }
func (k *testClock) sleep(d time.Duration) { k.now, k.up = k.now.Add(d), k.up+d }
func (k *testClock) set(d time.Duration)   { k.now = k.now.Add(d) }

var clockT0 = time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)

func watchClock(t *testing.T, w *clockWatch, dir string, k *testClock) {
	t.Helper()
	w.count, w.uptime = func() time.Duration { return k.mono }, func() time.Duration { return k.up }
	w.start(dir, k.now)
}

func TestClockWatchJumps(t *testing.T) {
	for _, tc := range []struct {
		name            string
		do              func(k *testClock)
		settled, steady bool
	}{
		{"time passes", func(k *testClock) { k.pass(time.Hour) }, true, true},
		{"a small correction", func(k *testClock) { k.set(20 * time.Second) }, true, true},
		{"an hour back", func(k *testClock) { k.set(-time.Hour) }, true, false},
		{"three years forward", func(k *testClock) { k.set(3 * 365 * 24 * time.Hour) }, false, false},
		{"thirty days back", func(k *testClock) { k.set(-30 * 24 * time.Hour) }, false, false},
		{"a week asleep", func(k *testClock) { k.sleep(7 * 24 * time.Hour) }, true, true},
		{"before Outpost existed", func(k *testClock) { k.set(-7 * 365 * 24 * time.Hour) }, false, false},
	} {
		k, w := &testClock{now: clockT0, up: time.Hour}, &clockWatch{}
		watchClock(t, w, t.TempDir(), k)
		k.pass(clockSteadyFor + time.Minute)
		tc.do(k)
		if got := w.settled(k.now); got != tc.settled {
			t.Errorf("%s: settled = %v", tc.name, got)
		}
		if got := w.steady(k.now); got != tc.steady {
			t.Errorf("%s: steady = %v", tc.name, got)
		}
		if k.now.After(transfer.ClockFloor) {
			k.pass(clockHold)
			if !w.settled(k.now) || !w.steady(k.now) {
				t.Errorf("%s: still not trusted a day later", tc.name)
			}
		}
	}
	var none clockWatch
	if !none.settled(time.Time{}) || !none.steady(time.Time{}) || none.impossible(time.Time{}) {
		t.Error("a watch that was not started must trust the clock")
	}
}

func TestClockWatchAcrossRestarts(t *testing.T) {
	dir, k := t.TempDir(), &testClock{now: clockT0}
	again := func() *clockWatch {
		w := &clockWatch{}
		k.mono = 0
		watchClock(t, w, dir, k)
		return w
	}
	if !again().settled(k.now) {
		t.Fatal("the first start must trust the clock")
	}
	k.now = k.now.Add(time.Hour)
	if !again().settled(k.now) {
		t.Fatal("an hour off is nothing")
	}
	k.now = k.now.Add(90 * 24 * time.Hour)
	if again().settled(k.now) {
		t.Fatal("90 days ahead of the last time seen: wait")
	}
	k.now = k.now.Add(time.Minute)
	w := again()
	if w.settled(k.now) {
		t.Fatal("another restart must not end the wait")
	}
	k.pass(clockHold + time.Second)
	if !w.settled(k.now) {
		t.Fatal("a day later the clock is taken as right")
	}
}

// aheadController has a clock that was set years ahead a moment ago.
func aheadController(t *testing.T) (*Controller, *testClock) {
	c := testController(t)
	k := &testClock{now: time.Now()}
	watchClock(t, &c.clk, c.dataDir, k)
	k.set(3 * 365 * 24 * time.Hour)
	return c, k
}

func TestNothingIsDeletedByAgeAfterAJump(t *testing.T) {
	c, k := aheadController(t)
	real := time.Now()
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1"}}
	h := &nodeHist{daily: []histPoint{{T: real.Add(-48 * time.Hour).Unix()}}, coarse: []histPoint{{T: real.Add(-time.Hour).Unix()}}}
	c.liveLocked("n1").hist = h
	c.mu.Lock()
	c.recordHistLocked("n1", &Heartbeat{}, k.now)
	c.sessions = map[sessKey]time.Time{"a": real.Add(time.Hour)}
	c.sessMeta = map[sessKey]sessionMeta{}
	c.sweepAuthLocked(k.now)
	c.mu.Unlock()
	if len(h.daily) != 2 || len(h.coarse) != 2 {
		t.Errorf("history points were dropped: %d daily, %d coarse", len(h.daily), len(h.coarse))
	}
	if len(c.sessions) != 1 {
		t.Error("the sign-in was dropped")
	}
	l := c.spendLedger()
	l.mu.Lock()
	l.monthLocked("2026-12").Days["03"] = &spendDay{Claude: 1}
	l.pruneLocked(k.now)
	l.mu.Unlock()
	if l.Months["2026-12"] == nil {
		t.Error("spending was dropped")
	}
	u := c.localUsage()
	u.Days["2026-12-03"] = &localDay{Calls: 1}
	u.mu.Lock()
	u.saveLocked(k.now)
	u.mu.Unlock()
	if u.Days["2026-12-03"] == nil {
		t.Error("local usage was dropped")
	}
	old := nodeEvent{T: real.Add(-time.Hour), Kind: "restart"}
	if len(trimNodeEvents([]nodeEvent{old}, k.now, c.clk.settled(k.now))) != 1 {
		t.Error("node history was dropped")
	}
}

// What was written while the clock was ahead is put right a day after it was set back.
func TestTidyFutureDates(t *testing.T) {
	c := testController(t)
	now := time.Now()
	far := now.AddDate(3, 0, 0)
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1"}}
	c.liveLocked("n1").hist = &nodeHist{daily: []histPoint{{T: now.Unix()}, {T: far.Unix()}}}
	c.energyLocked().Days[far.Format(time.DateOnly)] = map[string]float64{"n1": 7}
	c.nodeEventsStore().events["n1"] = []nodeEvent{{T: now.Add(-time.Hour), Kind: "restart"}, {T: far, Kind: "restart"}}
	l := c.spendLedger()
	l.mu.Lock()
	l.addLocked(now, "claude", "t1", "One", "Claude", 1, 1, 1, 0.5)
	l.addLocked(far, "claude", "t1", "One", "Claude", 1, 1, 1, 0.25)
	l.mu.Unlock()
	c.localUsage().Days[far.Format(time.DateOnly)] = &localDay{Calls: 2, Out: 9}
	c.chats = map[string]*Chat{"c1": {ID: "c1", dir: t.TempDir(), Updated: far}, "c2": {ID: "c2", dir: t.TempDir(), Updated: now.Add(-time.Hour)}}

	c.tidyFutureDates(now)
	if n := len(c.peekLiveLocked("n1").hist.daily); n != 1 {
		t.Errorf("%d daily points", n)
	}
	if got := c.energy.Days[now.Format(time.DateOnly)]["n1"]; got != 7 || len(c.energy.Days) != 1 {
		t.Errorf("energy %v", c.energy.Days)
	}
	if n := len(c.nodeEv.events["n1"]); n != 1 {
		t.Errorf("%d events", n)
	}
	if got := l.monthTotal(now); got != 0.75 || len(l.Months) != 1 || l.Months[monthKey(now)].Tasks["t1"].Calls != 2 {
		t.Errorf("spent %v in %d months", got, len(l.Months))
	}
	if d := c.localUsage().Days[now.Format(time.DateOnly)]; d == nil || d.Calls != 2 || d.Out != 9 {
		t.Errorf("local usage %+v", c.localUsage().Days)
	}
	if !c.chats["c1"].Updated.Equal(now) || c.chats["c2"].Updated.Equal(now) {
		t.Error("only the chat from the future moves to now")
	}
}

func TestHistoryStaysInOrderWhenTheClockGoesBack(t *testing.T) {
	var pts []histPoint
	t0 := clockT0
	for _, off := range []int{0, 1, 500, 2, 2, 3} {
		mergeHist(&pts, histStep, 100, t0.Add(time.Duration(off)*histStep), histPoint{CPU: 1}, false)
	}
	for i := 1; i < len(pts); i++ {
		if pts[i].T <= pts[i-1].T {
			t.Fatalf("points out of order: %+v", pts)
		}
	}
	if len(pts) != 3 || pts[0].n[0] != 2 { // 0 and 1 were too old at 500; 2 came twice
		t.Fatalf("got %+v", pts)
	}
}

func TestSchedulesAndAWrongClock(t *testing.T) {
	loc := time.Local
	at := func(d, h, m int) time.Time { return time.Date(2027, 3, d, h, m, 0, 0, loc) }
	setup := func(next time.Time) (*Controller, *Template) {
		c := testController(t)
		// The account does not exist, so a started run is noted as not started and no task is made.
		tp := &Template{ID: "tpl_1", Owner: "nobody", Schedule: &Schedule{Every: "daily", At: "02:30"}, NextRun: &next}
		c.templates = []*Template{tp}
		return c, tp
	}
	c, tp := setup(at(2, 2, 30).AddDate(3, 0, 0)) // planned while the clock was three years ahead
	c.runDue(at(1, 12, 0))
	if !tp.NextRun.Equal(at(2, 2, 30)) || len(tp.Runs) != 0 {
		t.Errorf("planned for %v, runs %v", tp.NextRun, tp.Runs)
	}

	c, tp = setup(at(2, 2, 30))
	c.runDue(at(2, 2, 30).Add(time.Second))
	if len(tp.Runs) != 1 {
		t.Fatalf("runs %v", tp.Runs)
	}
	c.runDue(at(2, 2, 10)) // the clock is set back twenty minutes: 02:30 comes a second time
	c.runDue(at(2, 2, 31))
	if len(tp.Runs) != 1 || !tp.NextRun.Equal(at(3, 2, 30)) {
		t.Errorf("a run was repeated: %v, next %v", tp.Runs, tp.NextRun)
	}

	c, tp = setup(at(2, 2, 30))
	c.runDue(at(20, 9, 0)) // the clock is set forward, or the controller slept
	if len(tp.Runs) != 1 || tp.Runs[0].Kind != "missed" || !tp.NextRun.Equal(at(21, 2, 30)) {
		t.Errorf("runs %v, next %v", tp.Runs, tp.NextRun)
	}
	c.runDue(at(1, 12, 0)) // it was a wrong clock: the run listed as missed is still to come
	if !tp.NextRun.Equal(at(2, 2, 30)) {
		t.Errorf("next %v", tp.NextRun)
	}

	// A start in 2020 keeps the plan, and nothing runs until the clock is right.
	c, tp = setup(at(2, 2, 30))
	c.saveTemplatesLocked()
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, loc)
	watchClock(t, &c.clk, c.dataDir, &testClock{now: past})
	c.runDue(past.AddDate(0, 0, 3))
	if !tp.NextRun.Equal(at(2, 2, 30)) || len(tp.Runs) != 0 {
		t.Errorf("runs %v, next %v", tp.Runs, tp.NextRun)
	}
}

func TestLoadKeepsAPlanLaterThanTheClock(t *testing.T) {
	c := testController(t)
	next := time.Now().AddDate(2, 0, 0).Truncate(time.Second) // the clock now reads two years earlier than at the last run
	c.templates = []*Template{{ID: "tpl_1", Schedule: &Schedule{Every: "daily", At: "02:30"}, NextRun: &next}}
	c.saveTemplatesLocked()
	c.loadTemplates()
	if got := c.templates[0].NextRun; !got.Equal(next) {
		t.Errorf("planned for %v, want %v", got, next)
	}
}

// In Chile summer time starts at midnight, so that day has no 00:00.
func TestSchedulesOverSummerTime(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skip("no time zone data")
	}
	for _, every := range []string{"daily", "weekly"} {
		s := &Schedule{Every: every, At: "09:00", Weekday: 0} // Sunday 2026-09-06 has no midnight
		for h := 10; h < 24; h++ {
			if got, want := s.next(time.Date(2026, 9, 5, h, 0, 0, 0, loc)), time.Date(2026, 9, 6, 9, 0, 0, 0, loc); !got.Equal(want) {
				t.Fatalf("%s from %d:00: %v, want %v", every, h, got, want)
			}
		}
	}
	if got, want := nextDigest(time.Date(2026, 9, 6, 5, 0, 0, 0, loc), 0), time.Date(2026, 9, 7, 0, 0, 0, 0, loc); !got.Equal(want) {
		t.Errorf("digest %v, want %v", got, want)
	}
	// A year of every local hour: each daily run comes exactly once a day, at its hour (03:00 on the day without a 02:30).
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no time zone data")
	}
	s, at, days := &Schedule{Every: "daily", At: "02:30"}, time.Date(2027, 1, 1, 0, 0, 0, 0, ny), 0
	for at.Year() == 2027 {
		n := s.next(at)
		if days > 0 && n.YearDay() != at.YearDay()+1 && n.Year() == 2027 {
			t.Fatalf("after %v comes %v", at, n)
		}
		at = n
		days++
	}
	if days != 366 {
		t.Errorf("%d runs in 365 days", days-1)
	}
}

func TestClockWarnings(t *testing.T) {
	c := testController(t)
	c.nodes, c.conns = map[string]*NodeRec{}, map[string]*nodeConn{}
	for _, lv := range c.lives {
		lv.clockSkew, lv.hasSkew = 0, false
	}
	node := func(id string, off time.Duration) {
		c.nodes[id], c.conns[id] = &NodeRec{ID: id}, &nodeConn{}
		c.liveLocked(id).setSkew(off)
	}
	node("a", 3*time.Hour)
	if w := c.clockWarningLocked(time.Now()); w != "" || c.clockOffLocked("a") != 10800 {
		t.Errorf("one node against the controller: %q, %d", w, c.clockOffLocked("a"))
	}
	node("b", 0)
	node("c", time.Second)
	if w := c.clockWarningLocked(time.Now()); w != "" || c.clockOffLocked("c") != 0 {
		t.Errorf("one wrong node of three blamed the controller: %q", w)
	}
	node("b", 3*time.Hour+2*time.Second)
	if w := c.clockWarningLocked(time.Now()); w == "" {
		t.Error("two of three nodes agree that the controller is behind")
	}
}

func TestNodesConfirmOrDoubtTheClock(t *testing.T) {
	c := testController(t)
	c.nodes, c.conns = map[string]*NodeRec{}, map[string]*nodeConn{}
	for _, lv := range c.lives {
		lv.clockSkew, lv.hasSkew = 0, false
	}
	node := func(id string, off time.Duration) {
		c.nodes[id], c.conns[id] = &NodeRec{ID: id}, &nodeConn{}
		c.liveLocked(id).setSkew(off)
	}
	k, far := &testClock{now: time.Now()}, 40*24*time.Hour
	watchClock(t, &c.clk, c.dataDir, k)
	node("a", far)
	k.pass(time.Hour)
	if c.clockTick(k.now); !c.clk.settled(k.now) {
		t.Error("one node with a dead battery must not stop the clean-up")
	}
	node("b", 0)
	if c.clockTick(k.now); !c.clk.settled(k.now) {
		t.Error("nor one of two")
	}
	node("b", far)
	if c.clockTick(k.now); c.clk.settled(k.now) {
		t.Error("both nodes are on another day: nothing may be deleted by age")
	}
	node("a", 0)
	node("b", 0)
	k.set(5 * 24 * time.Hour)
	if c.clockTick(k.now); c.clk.settled(k.now) {
		t.Error("what the nodes said before the jump confirms nothing")
	}
	k.pass(2 * time.Minute)
	if c.clockTick(k.now); !c.clk.settled(k.now) {
		t.Error("the nodes have the same time now: no need to wait a day")
	}
}

// A machine whose clock is some hours behind until time sync answers must not lose the last hours.
func TestTidyWaitsForADay(t *testing.T) {
	c := testController(t)
	now := time.Now()
	k := &testClock{now: now.Add(-5 * time.Hour)}
	watchClock(t, &c.clk, c.dataDir, k)
	c.nodeEventsStore().events["n1"] = []nodeEvent{{T: now.Add(-time.Minute), Kind: "restart"}}
	c.clockTick(k.now)
	k.pass(time.Hour)
	c.clockTick(k.now)
	if len(c.nodeEventsStore().events["n1"]) != 1 {
		t.Fatal("a true event was dropped")
	}
	c.nodeEventsStore().events["n1"][0].T = now.AddDate(3, 0, 0)
	k.pass(clockHold)
	if c.clockTick(k.now); len(c.nodeEventsStore().events["n1"]) != 0 {
		t.Error("an event from the future is still there a day later")
	}
}

func TestSummaryIsNotSentTwice(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2027, 3, d, h, m, 0, 0, time.Local) }
	next := afterSent(nextDigest, at(2, 8, 0), 24*time.Hour)
	if got := next(at(2, 7, 58), 8); !got.Equal(at(3, 8, 0)) {
		t.Errorf("set back across the hour: %v", got)
	}
	if got := next(at(1, 7, 0).AddDate(-1, 0, 0), 8); got.Year() != 2026 {
		t.Errorf("sent while a year ahead: %v", got)
	}
}

func TestBackupsAndAWrongClock(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.Local)
	name := func(d time.Duration) string {
		return "/b/outpost-backup-" + now.Add(d).Format("20060102-150405") + ".opb"
	}
	day := 24 * time.Hour
	if got := newestBackup([]string{name(-3 * day), name(900 * day)}, now); got != "" {
		t.Errorf("%s stands in the way of tonight's backup", got)
	}
	if got := newestBackup([]string{name(-3 * day), name(-2 * time.Hour), name(900 * day)}, now); got != name(-2*time.Hour) {
		t.Errorf("got %q", got)
	}
	if got := newestBackup([]string{name(30 * time.Minute)}, now); got == "" {
		t.Error("half an hour ahead is still today's backup")
	}
}

func TestSettledBuildWaitsWithAWrongClock(t *testing.T) {
	now := clockT0
	st := &settledState{Build: "b100", Since: now.AddDate(3, 0, 0)}
	if got, changed := st.decide(now, "n1", "b200", nil); got != "b100" || !changed || !st.Since.Equal(now) {
		t.Fatalf("got %s, since %v", got, st.Since)
	}
	if got, _ := st.decide(now.Add(settledMinAge+time.Minute), "n1", "b200", nil); got != "b200" {
		t.Fatalf("the wait never ends: still %s", got)
	}
}

func TestSessionsAndInvitesFromTheFuture(t *testing.T) {
	c := testController(t)
	now := time.Now()
	c.sessions = map[sessKey]time.Time{"future": now.AddDate(3, 0, 0), "ok": now.Add(time.Hour), "over": now.Add(-time.Hour)}
	c.sessMeta = map[sessKey]sessionMeta{}
	c.mu.Lock()
	c.sweepAuthLocked(now)
	c.mu.Unlock()
	if len(c.sessions) != 2 || c.sessions["future"].Sub(now) > sessionTTL {
		t.Errorf("sessions %v", c.sessions)
	}
	if inviteOpen(now.AddDate(3, 0, 0), now) || !inviteOpen(now.Add(inviteLife), now) || inviteOpen(now.Add(-time.Second), now) {
		t.Error("an invite link is good for a day, no more")
	}
	c.users = []*User{{ID: "u1", InviteHash: "x", InviteExp: now.AddDate(0, 1, 0)}}
	c.mu.Lock()
	c.sweepAuthLocked(now)
	c.mu.Unlock()
	if e := c.users[0].InviteExp; !e.Equal(now.Add(inviteLife)) {
		t.Errorf("the link is good until %v", e)
	}
	// Signed in before the clock went ahead: still on file after a start with the wrong date.
	k := &testClock{now: now}
	watchClock(t, &c.clk, c.dataDir, k)
	b, _ := json.Marshal(sessionsFile{Format: sessionsFormat, Sessions: map[sessKey]savedSession{"mine": {Expires: now.Add(time.Hour)}}})
	if err := os.WriteFile(filepath.Join(c.dataDir, "sessions.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	k.set(-40 * 24 * time.Hour)
	c.clk.settled(k.now)
	c.sessions = map[sessKey]time.Time{}
	c.loadSessions()
	if len(c.sessions) != 1 {
		t.Error("the sign-in is gone")
	}
}

func TestIsDueAndPauseOver(t *testing.T) {
	now := clockT0
	for _, tc := range []struct {
		age  time.Duration
		want bool
	}{{25 * time.Hour, true}, {time.Hour, false}, {-10 * time.Minute, false}, {-1000 * time.Hour, true}} {
		if got := isDue(now.Add(-tc.age), now, 24*time.Hour); got != tc.want {
			t.Errorf("age %v: %v", tc.age, got)
		}
	}
	if !pauseOver(now.Add(-time.Second), now) || pauseOver(now.Add(time.Second), now) {
		t.Error("pauseOver")
	}
}

func TestCertDates(t *testing.T) {
	right := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, made := range []time.Time{time.Unix(0, 0), right, right.AddDate(9, 0, 0)} {
		from, to := transfer.CertDates(made)
		if from.After(right) || to.Before(right.AddDate(5, 0, 0)) {
			t.Errorf("made at %v: good from %v to %v", made, from, to)
		}
	}
}

func TestSpanText(t *testing.T) {
	for d, want := range map[time.Duration]string{3 * time.Hour: "3 hours", -2 * 365 * 24 * time.Hour: "2 years", 24 * time.Hour: "1 day", 90 * time.Second: "2 minutes", 5 * time.Second: "5 seconds"} {
		if got := spanText(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

// A task that was made before the clock went wrong but went on while it was ahead: its last activity orders the sidebar,
// its end decides when it is cleaned up, and a mark from the future would hide every follow-up.
func TestTidyFutureDatesOfOldTasks(t *testing.T) {
	c := testController(t)
	now := time.Now()
	far, made := now.AddDate(3, 0, 0), now.Add(-48*time.Hour)
	old := func(id string, at time.Time) *Task {
		end, mark := at, at
		return &Task{ID: id, dir: t.TempDir(), Status: "done", Created: made, Ended: &end, ResolvedAt: &mark, Messages: []TaskMessage{{ID: "m1", Time: made}, {ID: "m2", Time: at}}}
	}
	was := now.Add(-time.Hour)
	c.tasks = map[string]*Task{"t1": old("t1", far), "t2": old("t2", was)}
	sent := c.tasks["t1"].summaryLocked() // an answer that is still being written out
	c.tidyFutureDates(now)
	a, b := c.tasks["t1"], c.tasks["t2"]
	if s := a.summaryLocked(); !s.Updated.Equal(now) || !s.Ended.Equal(now) || !a.ResolvedAt.Equal(now) || !s.Created.Equal(made) || !a.Messages[0].Time.Equal(made) {
		t.Errorf("updated %v, ended %v, resolved %v, created %v", s.Updated, s.Ended, a.ResolvedAt, s.Created)
	}
	if !sent.Ended.Equal(far) {
		t.Error("a summary that was already handed out was changed")
	}
	if !b.Ended.Equal(was) || !b.Messages[1].Time.Equal(was) {
		t.Error("a task with true dates was changed")
	}
}

// Clean-ups by age that a person starts are refused while the clock is certainly wrong: with a date years ahead everything is old.
func TestCleanUpByHandWaitsForTheClock(t *testing.T) {
	c := testController(t)
	c.loadSettings()
	c.nodes, c.conns = map[string]*NodeRec{}, map[string]*nodeConn{}
	for _, lv := range c.lives {
		lv.clockSkew, lv.hasSkew = 0, false
	}
	for _, id := range []string{"a", "b"} { // both say that the controller is three years ahead
		c.nodes[id], c.conns[id] = &NodeRec{ID: id}, &nodeConn{}
		c.liveLocked(id).setSkew(-3 * 365 * 24 * time.Hour)
	}
	dir, end := t.TempDir(), time.Now().AddDate(-3, 0, 0)
	if err := os.MkdirAll(filepath.Join(dir, "rounds", "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.tasks = map[string]*Task{"t1": {ID: "t1", dir: dir, Status: "done", Ended: &end}}
	c.conns["c"], c.nodes["c"] = &nodeConn{}, &NodeRec{ID: "c"}
	c.liveLocked("c").setSkew(-3 * time.Minute)
	c.liveLocked("a").setSkew(-3 * time.Minute)
	c.liveLocked("b").setSkew(0)
	if c.refuseByAge(httptest.NewRecorder()) {
		t.Error("refused for a clock that is three minutes ahead")
	}
	c.liveLocked("a").setSkew(-3 * 365 * 24 * time.Hour)
	c.liveLocked("b").setSkew(-3 * 365 * 24 * time.Hour)
	for name, call := range map[string]func(w http.ResponseWriter, r *http.Request){"tasks": c.handleStorageSettings, "chats": c.handleStorageClearRuns, "models": c.handleModelCleanupRun} {
		w := httptest.NewRecorder()
		call(w, httptest.NewRequest("POST", "/x", strings.NewReader(`{"cleanup_days":30,"run":true,"older_than_days":30,"days":30,"picks":[{"name":"m"}]}`)))
		if w.Code != 409 || !strings.Contains(w.Body.String(), "clock looks wrong") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "rounds")); err != nil {
		t.Error("removed all the same")
	}
}

// wallAhead is time.Now() as a program notes it while the clock is ahead: only the wall part is off, the seconds counted go on.
func wallAhead(d time.Duration) time.Time {
	t := time.Now()
	type parts struct { // time.Time: with a monotonic reading, wall holds a flag, 33 bits of seconds and 30 of nanoseconds
		wall uint64
		ext  int64
		loc  *time.Location
	}
	(*parts)(unsafe.Pointer(&t)).wall += uint64(d/time.Second) << 30
	return t
}

// The controller kept running all the while, so its dates still carry the seconds counted.
func TestTidyFutureDatesWithoutARestart(t *testing.T) {
	c := testController(t)
	far := wallAhead(3 * 365 * 24 * time.Hour)
	if far.Round(0).Sub(time.Now().Round(0)) < 1000*24*time.Hour || time.Until(far) > time.Hour {
		t.Skip("time.Time is laid out differently in this version of Go")
	}
	end := far
	c.tasks = map[string]*Task{"t1": {ID: "t1", dir: t.TempDir(), Status: "done", Created: far, Ended: &end, Messages: []TaskMessage{{Time: far}}}}
	c.chats = map[string]*Chat{"c1": {ID: "c1", dir: t.TempDir(), Updated: far}}
	c.nodeEventsStore().events["n1"] = []nodeEvent{{T: far, Kind: "restart"}}
	c.tidyFutureDates(time.Now())
	soon := time.Now().Add(time.Hour).Round(0)
	tk := c.tasks["t1"]
	if tk.Created.After(soon) || tk.Ended.After(soon) || tk.Messages[0].Time.After(soon) || c.chats["c1"].Updated.After(soon) || len(c.nodeEv.events["n1"]) != 0 {
		t.Errorf("still in the future: %v %v %v %v, %d events", tk.Created, tk.Ended, tk.Messages[0].Time, c.chats["c1"].Updated, len(c.nodeEv.events["n1"]))
	}
}

func TestTidyDoesNotHideAFollowUp(t *testing.T) {
	now := time.Now().Round(0)
	far := now.AddDate(3, 0, 0)
	for name, tc := range map[string]struct {
		last time.Time
		want bool
	}{
		"nothing after the mark":                {far.Add(-time.Hour), true},
		"a follow-up while the clock was ahead": {far.Add(2 * time.Hour), false},
		"a follow-up after it was put right":    {now.Add(-time.Hour), false},
	} {
		mark, end := far, tc.last
		tk := &Task{Status: "failed", Created: now.Add(-48 * time.Hour), Ended: &end, ResolvedAt: &mark, Messages: []TaskMessage{{Time: tc.last}}}
		tk.tidyFutureLocked(now, now.Add(clockFuture))
		if got := tk.summaryLocked().Resolved; got != tc.want {
			t.Errorf("%s: resolved = %v", name, got)
		}
	}
}
