package main

// The morning summary: once a day at the chosen hour, one notification that
// lists what finished or failed since the last summary and what is waiting
// for you. Off until ticked in Settings → Display and alerts → Notifications. Nothing is sent on a
// day with nothing to report. Only the admin's own tasks are named: another person's never go to the ntfy topic
// or the webhook (deliverNotificationTo).

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// digestText builds the summary of tasks that ended after since. It returns
// "" when there is nothing to say.
func (c *Controller) digestText(since time.Time) string {
	c.mu.Lock()
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	var offline []string
	for id, n := range c.nodes {
		if ok := c.peekLiveLocked(id).conn != nil; !ok {
			offline = append(offline, displayName(n))
		}
	}
	c.mu.Unlock()
	type row struct {
		title string
		at    time.Time
	}
	var done, failed, waiting []row
	for _, t := range tasks {
		if !owns(adminID, t.Owner) {
			continue // as with every other notification: the ntfy topic and webhook are the admin's
		}
		t.mu.Lock()
		title := strings.TrimSpace(t.Title)
		if title == "" {
			title = t.ID
		}
		switch {
		case t.Ended != nil && t.Ended.After(since) && t.Status == "done" && !t.Held:
			done = append(done, row{title, *t.Ended})
		case t.Ended != nil && t.Ended.After(since) && t.Status == "failed":
			failed = append(failed, row{title, *t.Ended})
		case t.Status == "awaiting_answers" || t.Status == "awaiting_approval" || t.Status == "paused_cap" || t.Status == "interrupted" && !t.ProjectPaused || t.waitsHeldLocked():
			waiting = append(waiting, row{title, t.Created})
		}
		t.mu.Unlock()
	}
	if len(done)+len(failed)+len(waiting) == 0 {
		return ""
	}
	list := func(rs []row) string {
		sort.Slice(rs, func(i, j int) bool { return rs[i].at.Before(rs[j].at) })
		var names []string
		for i, r := range rs {
			if i == 5 {
				names = append(names, fmt.Sprintf("and %d more", len(rs)-5))
				break
			}
			names = append(names, r.title)
		}
		return strings.Join(names, "; ")
	}
	var parts []string
	if len(done) > 0 {
		parts = append(parts, fmt.Sprintf("Finished (%d): %s.", len(done), list(done)))
	}
	if len(failed) > 0 {
		parts = append(parts, fmt.Sprintf("Failed (%d): %s.", len(failed), list(failed)))
	}
	if len(waiting) > 0 {
		parts = append(parts, fmt.Sprintf("Waiting for you (%d): %s.", len(waiting), list(waiting)))
	}
	if len(offline) > 0 {
		sort.Strings(offline)
		parts = append(parts, "Offline nodes: "+strings.Join(offline, ", ")+".")
	}
	return strings.Join(parts, " ")
}

// nextDigest is the next time the summary is due at hour h (local time).
func nextDigest(now time.Time, h int) time.Time {
	for i := 0; ; i++ { // each day's own h o'clock: adding a day to a time that a clock change moved would keep it moved
		if t := time.Date(now.Year(), now.Month(), now.Day()+i, h, 0, 0, 0, now.Location()); t.After(now) || i > 2 {
			return t
		}
	}
}

// waitForHour sleeps until due, in short steps so a changed hour (hour) is picked up, and so is a clock that was ahead when
// due was worked out (next). It returns false when due has to be worked out again.
func waitForHour(due time.Time, hour func() int, next func(now time.Time, h int) time.Time) bool {
	h := hour()
	for time.Now().Before(due) {
		time.Sleep(min(time.Until(due), 5*time.Minute))
		if hour() != h || next(time.Now(), h).Before(due) {
			return false
		}
	}
	return true
}

// afterSent wraps next so that it does not name the hour the last summary was for again when the clock is set back a
// little. A last one more than every ahead was sent while the clock was wrong, and does not count.
func afterSent(next func(now time.Time, h int) time.Time, sent time.Time, every time.Duration) func(now time.Time, h int) time.Time {
	return func(now time.Time, h int) time.Time {
		if sent.After(now) && sent.Sub(now) <= every {
			now = sent
		}
		return next(now, h)
	}
}

func (c *Controller) digestHour() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.Notify.digestHour()
}

// digestLoop sends the summary each day. The first one covers the last 24 hours.
func (c *Controller) digestLoop() {
	last := time.Now().Add(-24 * time.Hour)
	var sent time.Time // the hour the last summary was for
	for {
		next := afterSent(nextDigest, sent, 24*time.Hour)
		due := next(time.Now(), c.digestHour())
		if !waitForHour(due, c.digestHour, next) {
			continue
		}
		sent = due
		c.mu.Lock()
		on := c.settings.Notify.eventOn("digest")
		c.mu.Unlock()
		if on {
			if now := time.Now().Round(0); last.After(now) {
				last = now.Add(-24 * time.Hour) // the clock was ahead at the last summary
			}
			if text := c.digestText(last); text != "" {
				c.deliverNotification("digest", "Outpost summary", text, "")
			}
		}
		last = time.Now()
	}
}
