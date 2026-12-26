package main

import (
	"strings"
	"testing"
	"time"
)

// stashWaits makes the wait for a node short, or none at all, for one test.
func stashWaits(t *testing.T, patience time.Duration) {
	p, l := stashPatience, stashLook
	stashPatience, stashLook = patience, 20*time.Millisecond
	t.Cleanup(func() { stashPatience, stashLook = p, l })
}

// Files added while the embedding node is away for a moment wait for it. All of them were marked failed within a
// second, and stayed so when the node was back.
func TestStashWaitsForANodeThatIsAway(t *testing.T) {
	stashWaits(t, time.Minute)
	for name, away := range map[string]func(c *Controller) (back func()){
		"offline": func(c *Controller) func() {
			conn := c.lives["n"].conn
			c.lives["n"].conn = nil
			return func() { c.lives["n"].conn = conn }
		},
		"resting": func(c *Controller) func() {
			c.liveLocked("n").cooldown = time.Now().Add(time.Hour)
			return func() { c.liveLocked("n").cooldown = time.Time{} }
		},
		"paused": func(c *Controller) func() {
			lv := c.liveLocked("n")
			old := lv.hb
			lv.hb = &Heartbeat{Paused: true}
			return func() { lv.hb = old }
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStashRig(t)
			v := r.create(`{"name":"M"}`)
			s := r.c.stashGet(v.ID)
			r.c.mu.Lock()
			back := away(r.c)
			r.c.mu.Unlock()
			r.upload(v.ID, "a.txt", "The pump.")
			r.upload(v.ID, "b.txt", "The filter.")
			waitFor(t, func() bool {
				s.mu.RLock()
				defer s.mu.RUnlock()
				return s.Resources[0].Status == resFailed || strings.HasPrefix(s.Resources[0].Warning, "Waiting")
			})
			time.Sleep(60 * time.Millisecond) // a few more looks
			s.mu.RLock()
			for _, x := range s.Resources {
				if x.Status == resFailed {
					t.Errorf("%s gave up while the node was away: %s", x.Name, x.Error)
				}
			}
			s.mu.RUnlock()
			r.c.mu.Lock()
			back()
			r.c.mu.Unlock()
			r.idle(s)
			for _, x := range s.Resources {
				if x.Status != resReady || x.Warning != "" {
					t.Errorf("after the node came back: %+v", x)
				}
			}
		})
	}
}

// The wait ends: with the patience for all files together, and at once when the folder is deleted or the file removed.
func TestStashWaitEnds(t *testing.T) {
	stashWaits(t, 50*time.Millisecond)
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	r.c.mu.Lock()
	r.c.lives["n"].conn = nil
	r.c.mu.Unlock()
	r.upload(v.ID, "a.txt", "The pump.")
	r.upload(v.ID, "b.txt", "The filter.")
	r.idle(s)
	for _, x := range s.Resources {
		if x.Status != resFailed || !strings.Contains(x.Error, "no node is online") || x.Warning != "" {
			t.Errorf("after the wait: %+v", x)
		}
	}
	stashPatience, stashLook = time.Hour, time.Hour
	r.upload(v.ID, "c.txt", "The valve.")
	waiting := func() bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return strings.HasPrefix(s.Resources[len(s.Resources)-1].Warning, "Waiting")
	}
	waitFor(t, waiting)
	r.do("DELETE", "/api/stash/"+v.ID+"/resources/"+s.Resources[2].ID, "")
	r.idle(s)
	r.upload(v.ID, "d.txt", "The seal.")
	waitFor(t, waiting)
	r.do("DELETE", "/api/stash/"+v.ID, "")
	r.idle(s)
}
