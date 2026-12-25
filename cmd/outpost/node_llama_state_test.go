package main

import "testing"

func TestLlamaState(t *testing.T) {
	name := map[llamaState]string{llamaNone: "none", llamaCold: "cold", llamaEnded: "ended", llamaNoRoom: "no room",
		llamaStarting: "starting", llamaTesting: "testing", llamaReady: "ready"}
	cold := &ModelLoad{Name: "slept"}
	pool := ModelLoad{Name: "m", RPC: []string{"192.0.2.7:1"}}
	for _, x := range []struct {
		what string
		l    *llamaMgr
		want llamaView
	}{
		{"nothing loaded", &llamaMgr{lastErr: "why"}, llamaView{state: llamaNone, lastErr: "why"}},
		{"starting", &llamaMgr{srv: fakeChild(), model: "m"}, llamaView{state: llamaStarting, model: "m"}},
		{"ready", &llamaMgr{srv: fakeChild(), ready: true, model: "m", busy: 2}, llamaView{state: llamaReady, model: "m", busy: 2}},
		{"a pool", &llamaMgr{srv: fakeChild(), ready: true, model: "m", opts: pool}, llamaView{state: llamaReady, model: "m", pooled: true}},
		{"a pool being tested", &llamaMgr{srv: fakeChild(), ready: true, model: "m", opts: pool, epoch: 4, testing: 4}, llamaView{state: llamaTesting, model: "m", pooled: true}},
		{"a test of an earlier load", &llamaMgr{srv: fakeChild(), ready: true, model: "m", epoch: 5, testing: 4}, llamaView{state: llamaReady, model: "m"}},
		{"unloaded for idleness", &llamaMgr{cold: cold, opts: pool}, llamaView{state: llamaCold, model: "slept"}},
		{"ended by itself", &llamaMgr{model: "m", opts: pool, lastErr: "gone"}, llamaView{state: llamaEnded, lastErr: "gone"}},
		{"out of memory", &llamaMgr{model: "m", noRoom: true}, llamaView{state: llamaNoRoom}},
		{"unloaded after it ran out of memory", &llamaMgr{noRoom: true}, llamaView{state: llamaNone}},
	} {
		if got := x.l.look(); got != x.want {
			t.Errorf("%s: %s %+v, want %s %+v", x.what, name[got.state], got, name[x.want.state], x.want)
		}
	}
	for s := range name {
		if s.answers() && !s.running() || s.running() != (s >= llamaStarting) {
			t.Errorf("%s: answers %v, running %v", name[s], s.answers(), s.running())
		}
	}
}
