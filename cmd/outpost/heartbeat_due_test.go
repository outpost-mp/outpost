package main

import (
	"testing"
	"time"
)

// The loop looks once a minute, and the time of a ping is noted when its answer is there, a moment after that look. Five
// looks later it was "not quite five minutes ago", so an outside monitor heard from the controller every six minutes.
func TestHeartbeatComesEveryFiveMinutes(t *testing.T) {
	var h heartbeatState
	start := time.Now()
	var pings []time.Duration
	for m := time.Duration(0); m <= 20*time.Minute; m += time.Minute {
		if now := start.Add(m); h.due("http://monitor.example.local/x", now) {
			pings = append(pings, m)
			h.url, h.at = "http://monitor.example.local/x", now.Add(300*time.Millisecond) // as heartbeatOnce does after the answer
		}
	}
	if len(pings) != 5 || pings[1] != heartbeatEvery {
		t.Errorf("pinged at %v, want every %v", pings, heartbeatEvery)
	}
}
