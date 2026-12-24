package main

import (
	"testing"
	"time"
)

func TestCrashesBefore(t *testing.T) {
	if crashesBefore(3, crashForget-time.Second) != 3 || crashesBefore(3, crashForget) != 0 {
		t.Error("only a run of crashForget wipes the count")
	}
}

// A server that used up its restarts long ago comes back after a good run, and stays down after a short one.
func TestServerComesBackAfterAGoodRun(t *testing.T) {
	for _, x := range []struct {
		name   string
		ran    time.Duration
		hung   bool
		revive bool
	}{{"good run", crashForget + time.Minute, false, true}, {"good run, then hung", crashForget + time.Minute, true, true}, {"crash loop", time.Second, false, false}} {
		t.Run(x.name, func(t *testing.T) {
			l, rt, pids := fakeLlamaProc(t)
			defer l.stop()
			e, _ := l.stopIf(l.begin())
			if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 3, e); err != nil {
				t.Fatal(err)
			}
			if err := l.waitReady(e, 10*time.Second); err != nil {
				t.Fatal(err)
			}
			l.mu.Lock()
			l.readyAt = time.Now().Add(-x.ran)
			first, exited := l.cmd, l.exited
			l.mu.Unlock()
			if x.hung {
				l.killHung()
			} else {
				_ = first.Process.Kill()
			}
			<-exited
			for noticed := false; !noticed; time.Sleep(time.Millisecond) { // until then it still counts as running
				l.mu.Lock()
				noticed = l.cmd != first
				l.mu.Unlock()
			}
			came := false
			for end := time.Now().Add(6 * time.Second); time.Now().Before(end) && !came; time.Sleep(50 * time.Millisecond) {
				_, came, _, _ = l.status()
			}
			if came != x.revive {
				t.Errorf("running again: %v, want %v (alive %v)", came, x.revive, fakeAlive(t, pids))
			}
		})
	}
}
