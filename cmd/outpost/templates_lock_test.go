package main

import (
	"encoding/json"
	"testing"
	"time"
)

// Review TS-1: the saved-task views locked a task while c.mu was held, and task code holds t.mu
// and then takes c.mu, so a state poll beside a dispatch could hang the controller. While a
// task's lock is held elsewhere, the state build and GET /api/templates must wait for it without
// holding c.mu, and then give the same answer as before.
func TestTemplateViewsDoNotLockTasksUnderControllerLock(t *testing.T) {
	ended := time.Now().Add(-time.Minute)
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, conns: map[string]*nodeConn{},
		tasks: map[string]*Task{
			"t1": {ID: "t1", Status: "running", Created: time.Now().Add(-90 * time.Second)},
			"t2": {ID: "t2", Status: "done", Created: ended.Add(-30 * time.Second), Ended: &ended},
		},
		templates: []*Template{{ID: "tpl", Name: "nightly", LastTask: "t1", Runs: []TplRun{
			{At: time.Now(), Task: "t1", Kind: "scheduled"},
			{At: ended, Task: "t2", Kind: "manual"},
			{At: ended, Task: "gone", Kind: "manual"},
			{At: ended, Kind: "skipped", Note: "still going"},
		}}},
	}
	for name, build := range map[string]func() []byte{
		"state": func() []byte { return c.stateJSON(&User{ID: adminID, Role: roleAdmin}) },
		"templates": func() []byte {
			b, err := c.templateViewsJSON(adminID)
			if err != nil {
				t.Error(err)
			}
			return b
		},
	} {
		tk := c.tasks["t1"]
		tk.mu.Lock() // a dispatch holds the task
		done := make(chan []byte, 1)
		go func() { done <- build() }()
		// The build must now be waiting for the task, not holding c.mu: task code that holds
		// t.mu takes c.mu next (c.nodeLabel), which is this lock.
		free := false
		for i := 0; i < 200 && !free; i++ {
			time.Sleep(5 * time.Millisecond)
			if free = c.mu.TryLock(); free {
				c.mu.Unlock()
			}
		}
		select {
		case <-done:
			tk.mu.Unlock()
			t.Fatalf("%s: answered without reading the task under its lock", name)
		default:
		}
		tk.mu.Unlock()
		if !free {
			t.Fatalf("%s: c.mu is held while waiting for a task's lock", name)
		}
		var b []byte
		select {
		case b = <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: did not finish", name)
		}
		var views []templateView
		if name == "state" {
			var st struct {
				Templates []templateView `json:"templates"`
			}
			if err := json.Unmarshal(b, &st); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, b)
			}
			views = st.Templates
		} else if err := json.Unmarshal(b, &views); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, b)
		}
		if len(views) != 1 || views[0].LastStatus != "running" || len(views[0].Runs) != 4 {
			t.Fatalf("%s: views %s", name, b)
		}
		r := views[0].Runs
		if r[0].Status != "running" || r[0].Seconds < 89 || r[0].Seconds > 120 {
			t.Errorf("%s: working run %+v", name, r[0])
		}
		if r[1].Status != "done" || r[1].Seconds != 30 {
			t.Errorf("%s: ended run %+v", name, r[1])
		}
		if r[2].Status != "" || r[2].Seconds != 0 || r[3].Status != "" || r[3].Seconds != 0 {
			t.Errorf("%s: a run with no task has a status: %+v %+v", name, r[2], r[3])
		}
	}
}
