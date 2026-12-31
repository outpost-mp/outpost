package main

import "testing"

// The cap of a task can be changed from its top bar, except while it waits at it: Resume does that.
func TestHandleTaskCap(t *testing.T) {
	c, _, _, _, _ := projectWithThreads(t)
	tk := &Task{ID: "t1", Status: "done", CapUSD: 2, dir: t.TempDir()}
	c.mu.Lock()
	c.tasks["t1"] = tk
	c.mu.Unlock()
	if w := post(c, c.handleTaskCap, "t1", `{"cap_usd":5}`); w.Code != 200 || tk.CapUSD != 5 {
		t.Fatalf("change: %d %v %s", w.Code, tk.CapUSD, w.Body)
	}
	for _, bad := range []string{`{"cap_usd":0}`, `{"cap_usd":-1}`, `{"cap_usd":1e9}`, `{}`, `x`} {
		if w := post(c, c.handleTaskCap, "t1", bad); w.Code != 400 || tk.CapUSD != 5 {
			t.Fatalf("%s: %d %v", bad, w.Code, tk.CapUSD)
		}
	}
	tk.Status, tk.capWaiting = "paused_cap", map[int]string{1: ""} // CapKind "": its own cap
	if w := post(c, c.handleTaskCap, "t1", `{"cap_usd":9}`); w.Code != 409 || tk.CapUSD != 5 {
		t.Fatalf("paused at its cap: %d %v", w.Code, tk.CapUSD)
	}
	tk.capWaiting, tk.CapKind = map[int]string{1: "monthly", 2: ""}, "monthly"
	if w := post(c, c.handleTaskCap, "t1", `{"cap_usd":9}`); w.Code != 200 || tk.CapUSD != 9 {
		t.Fatalf("paused at the monthly cap: %d %v", w.Code, tk.CapUSD)
	}
}
