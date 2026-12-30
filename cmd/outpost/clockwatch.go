package main

// A controller whose clock is wrong or jumps: a machine without a battery clock boots in 2020 until time sync
// answers, a virtual machine wakes up days behind, someone types the wrong year. Dates decide what is deleted, when saved
// tasks run and who is signed in, so one wrong hour must not do damage that lasts.
//
// clockWatch compares the wall clock with the monotonic one, which only counts seconds (and with the machine's uptime, so
// a sleep is not taken for a jump), and across restarts with the last time it saw (clock.json).
//   - settled: nothing is deleted because of its age, and nothing dated in the future is cleared away, until the clock has
//     gone clockHold without a big jump, or other machines confirm the time. A holiday with the controller switched off looks the same as a jump
//     and only delays the clean-up by a day.
//   - steady: the clock has not been set for some minutes. Saved tasks planned with a clock that was ahead are
//     planned again only then.
// Something is said in the web UI only when it is certain or likely: a date before this version existed, or most nodes
// agreeing on another time (warningLocked); one node that is off is named on that node.
//
// The zero value watches nothing and trusts the clock (tests, and code that runs without a controller).

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"outpost/internal/platform"
	"outpost/transfer"
)

const (
	clockStep    = time.Minute        // smaller corrections are nothing to speak of
	clockBigStep = 12 * time.Hour     // enough to matter to clean-ups that count in days
	clockLongOff = 3 * 24 * time.Hour // off for longer than this is treated as a possible jump
	clockHold    = 24 * time.Hour     // how long nothing is deleted by age after a big jump
	clockOffShow = 2 * time.Minute    // a node this far off is named on the Nodes page
	clockFuture  = time.Hour          // dated later than this from now = written while the clock was ahead
	clockSaveGap = 5 * time.Minute    // how often clock.json is written
	clockTick    = 30 * time.Second
)

// clockSteadyFor is how long the clock must have been left alone before plans made with it ahead are changed.
var clockSteadyFor = 10 * time.Minute

type clockWatch struct {
	mu       sync.Mutex
	path     string
	files    asyncFiles
	wall     time.Time     // the clock at the last look; zero = not watching
	mono, up time.Duration // the seconds counted by the program and by the machine then
	stepped  time.Duration // the last jump, or the start (as mono counts)
	hold     time.Duration // nothing is deleted by age before this (as mono counts)
	saved    time.Duration
	disagree bool                 // most nodes agree on another day
	tidied   bool                 // what is dated in the future was cleared since the last jump
	ownClock bool                 // counts with this machine's own clock, not a test's
	count    func() time.Duration // monotonic; tests replace both
	uptime   func() time.Duration
}

type clockFile struct {
	Seen  time.Time `json:"seen"`
	HoldS int64     `json:"hold_s,omitempty"` // seconds of the hold left
}

// start begins watching. It runs before anything is loaded that is dropped by age.
func (w *clockWatch) start(dir string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.path = filepath.Join(dir, "clock.json")
	if w.count == nil {
		w.ownClock = true
		w.count, w.uptime = func() time.Duration { return time.Duration(monoNow()) }, platform.MachineUptime
	}
	at := w.count()
	w.wall, w.mono, w.up, w.stepped = now.Round(0), at, w.uptime(), at
	var f clockFile
	if b, err := os.ReadFile(w.path); err == nil && json.Unmarshal(b, &f) == nil && !f.Seen.IsZero() {
		if f.HoldS > 0 {
			w.hold = at + min(time.Duration(f.HoldS)*time.Second, clockHold)
		}
		if gap := now.Sub(f.Seen); gap > clockLongOff || gap < -clockBigStep {
			log.Printf("clock: Outpost last ran at %s and it is now %s; nothing is deleted because of its age for a day, in case the clock is wrong", f.Seen.Local().Format(time.DateTime), now.Format(time.DateTime))
			w.hold = at + clockHold
		}
	}
	if now.Before(transfer.ClockFloor) {
		w.hold = at + clockHold
	}
	w.saveLocked(now)
}

func (w *clockWatch) saveLocked(now time.Time) {
	w.saved = w.count()
	b, _ := json.Marshal(clockFile{now.UTC(), int64(max(0, w.hold-w.saved).Seconds())})
	w.files.write(w.path, b, 0o600, keepPlain) // not here: w.mu is taken with c.mu held
}

// readNow is the time to look at, when w.mu is held. A caller read its time before it waited for that lock: taken
// for the present it would look like a clock set back. So the clock is read again (a test's clock is taken at its word).
func (w *clockWatch) readNow(now time.Time) time.Time {
	if w.ownClock && time.Since(now) > 0 {
		return time.Now()
	}
	return now
}

// lookLocked notices a jump since the last look and returns the seconds counted so far.
func (w *clockWatch) lookLocked(now time.Time) time.Duration {
	if w.wall.IsZero() {
		return 0
	}
	now = w.readNow(now)
	at := w.count()
	real, wall := at-w.mono, now.Round(0).Sub(w.wall)
	if (wall - real).Abs() < clockStep {
		return at
	}
	up := w.uptime()
	if up > 0 && w.up > 0 {
		real = max(real, up-w.up) // the machine slept: its uptime counts that, Go's clock may not
	}
	w.wall, w.mono, w.up = now.Round(0), at, up
	step := wall - real
	if step.Abs() < clockStep {
		return at
	}
	dir := "forward"
	if step < 0 {
		dir = "back"
	}
	log.Printf("clock: this machine's clock was set %s by %s; it is now %s", dir, spanText(step), now.Format(time.DateTime))
	w.stepped, w.tidied = at, false
	if step.Abs() >= clockBigStep {
		w.hold = at + clockHold
	}
	w.saveLocked(now)
	return at
}

// settled: ages can be trusted enough to delete by them. It takes only its own lock, so any other may be held.
func (w *clockWatch) settled(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	at := w.lookLocked(now)
	return w.wall.IsZero() || !w.disagree && at >= w.hold && !now.Before(transfer.ClockFloor)
}

// steady: nobody has set the clock for clockSteadyFor, and its date is possible.
func (w *clockWatch) steady(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	at := w.lookLocked(now)
	return w.wall.IsZero() || at-w.stepped >= clockSteadyFor && !now.Before(transfer.ClockFloor)
}

// impossible: the date is before this version of Outpost existed.
func (w *clockWatch) impossible(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.wall.IsZero() && now.Before(transfer.ClockFloor)
}

func (c *Controller) clockLoop() {
	for range time.Tick(clockTick) {
		c.clockTick(time.Now())
	}
}

func (c *Controller) clockTick(now time.Time) {
	c.mu.Lock()
	skews := c.nodeSkewsLocked()
	c.mu.Unlock()
	mid, same := agreedSkew(skews)
	w := &c.clk
	w.mu.Lock()
	now = w.readNow(now)
	at := w.lookLocked(now)
	w.disagree = same >= 2 && mid.Abs() >= clockBigStep
	if same >= 1 && mid.Abs() < clockOffShow && at-w.stepped >= clockStep { // reports from before a jump say nothing about it
		w.hold = 0 // other machines have the same time, so it is right
	}
	w.wall, w.mono, w.up = now.Round(0), at, w.uptime() // a clock that is slowly put right is no jump
	if at-w.saved >= clockSaveGap {
		w.saveLocked(now)
	}
	w.mu.Unlock()
	if !w.settled(now) {
		return
	}
	w.mu.Lock()
	at = w.count()
	do := !w.tidied && at-w.stepped >= clockHold // not before: the clock may be some hours behind until time sync answers
	w.tidied = w.tidied || do
	w.mu.Unlock()
	if do {
		c.tidyFutureDates(now)
	}
}

// agreedSkew is what most of the nodes say this machine's clock is off by, and how many say so; 0 of them when no more
// than half agree.
func agreedSkew(skews []time.Duration) (mid time.Duration, same int) {
	if len(skews) == 0 {
		return 0, 0
	}
	mid = skews[len(skews)/2]
	for _, s := range skews {
		if (s - mid).Abs() < clockStep {
			same++
		}
	}
	if 2*same <= len(skews) {
		return 0, 0
	}
	return mid, same
}

// nodeSkewsLocked lists how far the clocks of the connected nodes on other machines are from this one's.
func (c *Controller) nodeSkewsLocked() []time.Duration {
	var out []time.Duration
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		if n := c.nodes[id]; n != nil && !n.Local {
			if s, ok := c.peekLiveLocked(id).skew(); ok {
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)
	return out
}

// clockWarningLocked is the line at the top of the web UI while the controller's own clock is, or most likely is,
// wrong ("" otherwise). c.mu is held.
func (c *Controller) clockWarningLocked(now time.Time) string {
	if c.clk.impossible(now) {
		return "The controller's clock is wrong: it says " + now.Format("2 January 2006") + ". Saved tasks wait and nothing is cleaned up until it is right. Turn on time sync on that machine."
	}
	skews := c.nodeSkewsLocked()
	mid, same := agreedSkew(skews)
	if mid.Abs() < clockOffShow || same < 2 { // one node against the controller: the node is named, and either may be wrong
		return ""
	}
	word := "behind"
	if mid < 0 {
		word = "ahead"
	}
	return fmt.Sprintf("The controller's clock looks wrong: %d of %d nodes say it is %s %s. Saved tasks run by this clock. Turn on time sync on the controller.", same, len(skews), spanText(mid), word)
}

// clockOffLocked is how many seconds a connected node's clock is off, in steps of ten; 0 when it is about right.
func (c *Controller) clockOffLocked(id string) int64 {
	s, ok := c.peekLiveLocked(id).skew()
	if !ok || c.peekLiveLocked(id).conn == nil || s.Abs() < clockOffShow {
		return 0
	}
	return int64(math.Round(s.Seconds()/10)) * 10
}

// spanText is a length of time in one unit, for people: "3 hours", "2 years".
func spanText(d time.Duration) string {
	d = d.Abs()
	for _, u := range []struct {
		d time.Duration
		s string
	}{{365 * 24 * time.Hour, "year"}, {24 * time.Hour, "day"}, {time.Hour, "hour"}, {time.Minute, "minute"}} {
		if n := int(math.Round(float64(d) / float64(u.d))); n >= 2 || n == 1 && d >= u.d*9/10 {
			return countOf(n, u.s)
		}
	}
	return countOf(int(d.Seconds()), "second")
}

// isDue reports whether something done at last and repeated every so often is due again. A last time in the future
// was written while the clock was ahead, and must not put it off until then.
func isDue(last, now time.Time, every time.Duration) bool {
	age := now.Sub(last)
	return age >= every || age < -min(every, time.Hour)
}

// monoNow counts nanoseconds since the program started, whatever happens to the clock.
func monoNow() int64 { return int64(time.Since(procStarted)) }

// tidyFutureDates puts right what was written while the clock was ahead: usage is counted today, history points and
// events are dropped, and chats and tasks stop being "the newest" for years.
func (c *Controller) tidyFutureDates(now time.Time) {
	now = now.Round(0) // by the wall clock: two times noted by one run of the program are else compared by the seconds counted between them
	late := now.Add(clockFuture)
	c.mu.Lock()
	for _, lv := range c.lives {
		h := lv.hist
		if h == nil {
			continue
		}
		for _, pts := range []*[]histPoint{&h.pts, &h.coarse, &h.daily} {
			*pts = slices.DeleteFunc(*pts, func(p histPoint) bool { return p.T > late.Unix() })
		}
	}
	c.energyLocked().tidyFuture(now)
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()

	e := c.nodeEventsStore()
	e.mu.Lock()
	for id, list := range e.events {
		if kept := slices.DeleteFunc(list, func(ev nodeEvent) bool { return ev.T.After(late) }); len(kept) != len(list) {
			e.events[id] = kept
			e.saveLocked(c)
		}
	}
	e.mu.Unlock()
	c.spendLedger().tidyFuture(now)
	c.localUsage().tidyFuture(now)

	for _, t := range tasks {
		t.mu.Lock()
		if t.tidyFutureLocked(now, late) {
			t.saveLocked()
		}
		t.mu.Unlock()
	}
	c.chatMu.Lock()
	chats := make([]*Chat, 0, len(c.chats))
	for _, ch := range c.chats {
		chats = append(chats, ch)
	}
	c.chatMu.Unlock()
	for _, ch := range chats {
		ch.mu.Lock()
		if ch.Updated.After(late) {
			ch.Updated = now
			ch.saveLocked()
		}
		ch.mu.Unlock()
	}
}

// tidyFutureLocked moves the dates of a task that are later than late to now. The last message says when the task was last
// active, which orders the sidebar; the end decides when it is cleaned up. A resolved mark from the future would hide every
// follow-up until then: it stays only when the last message is from the future too and not later than the mark. t.mu is held.
func (t *Task) tidyFutureLocked(now, late time.Time) bool {
	changed := false
	if m := t.ResolvedAt; m != nil && m.After(late) {
		last := t.Created
		if n := len(t.Messages); n > 0 {
			last = t.Messages[n-1].Time
		}
		mark := now
		t.ResolvedAt, changed = &mark, true
		if !last.After(late) || last.After(m.Round(0)) || t.Ended != nil && t.Ended.After(m.Round(0)) {
			t.ResolvedAt = nil
		}
	}
	if t.Created.After(late) {
		t.Created, changed = now, true
	}
	if t.Ended != nil && t.Ended.After(late) { // a new pointer, and a new list below: answers being sent may still hold the old ones
		end := now
		t.Ended, changed = &end, true
	}
	future := func(m TaskMessage) bool { return m.Time.After(late) }
	if slices.ContainsFunc(t.Messages, future) {
		t.Messages, changed = slices.Clone(t.Messages), true
		for i := range t.Messages {
			if future(t.Messages[i]) {
				t.Messages[i].Time = now
			}
		}
	}
	return changed
}

func (e *energyLedger) tidyFuture(now time.Time) {
	today, last := now.Format(time.DateOnly), now.Add(clockFuture).Format(time.DateOnly)
	for d, m := range e.Days {
		if d <= last {
			continue
		}
		delete(e.Days, d)
		e.dirty = true
		if e.Days[today] == nil {
			e.Days[today] = map[string]float64{}
		}
		for id, wh := range m {
			e.Days[today][id] += wh
		}
	}
}

func (l *localUsage) tidyFuture(now time.Time) {
	today, last := now.Format(time.DateOnly), now.Add(clockFuture).Format(time.DateOnly)
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, d := range l.Days {
		if k <= last || d == nil {
			continue
		}
		delete(l.Days, k)
		t := l.Days[today]
		if t == nil {
			t = &localDay{}
			l.Days[today] = t
		}
		t.Calls, t.In, t.Cached, t.Out, t.Secs = t.Calls+d.Calls, t.In+d.In, t.Cached+d.Cached, t.Out+d.Out, t.Secs+d.Secs
	}
	for k, m := range l.Tokens {
		if k <= last[:7] {
			continue
		}
		delete(l.Tokens, k)
		for id, u := range m {
			if u != nil {
				l.tokenLocked(today[:7], id, u)
			}
		}
	}
	if l.TokensSince > last {
		l.TokensSince = today
	}
}

// tidyFuture counts what was spent in a month that has not come yet as spent today, so the monthly cap holds.
func (l *spendLedger) tidyFuture(now time.Time) {
	last := monthKey(now.Add(clockFuture))
	l.mu.Lock()
	defer l.mu.Unlock()
	changed := false
	for k, m := range l.Months {
		if k <= last || m == nil {
			continue
		}
		delete(l.Months, k)
		changed = true
		to := l.monthLocked(monthKey(now))
		day := to.Days[now.Format("02")]
		if day == nil {
			day = &spendDay{}
			to.Days[now.Format("02")] = day
		}
		for _, d := range m.Days {
			day.Claude, day.OpenRouter, day.Calls = day.Claude+d.Claude, day.OpenRouter+d.OpenRouter, day.Calls+d.Calls
		}
		for id, usd := range m.Projects {
			to.addProject(id, usd)
		}
		for id, t := range m.Tasks {
			if had := to.Tasks[id]; had != nil {
				had.Calls, had.In, had.Out, had.USD = had.Calls+t.Calls, had.In+t.In, had.Out+t.Out, had.USD+t.USD
				had.ClaudeUSD, had.ORUSD = had.ClaudeUSD+t.ClaudeUSD, had.ORUSD+t.ORUSD
			} else {
				to.Tasks[id] = t
			}
		}
	}
	if changed {
		_ = l.saveLocked()
	}
}
