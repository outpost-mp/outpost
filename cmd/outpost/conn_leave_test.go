package main

import (
	"context"
	"encoding/json"
	"runtime"
	"testing"
	"time"
)

// A command that is cut off because the node itself restarts was reported as "cancelled", as if somebody had stopped it:
// a task then went on without its tests and a picture showed as cancelled. A node that crashes was treated better.
func TestJobCutOffByARestartGoesToAnotherNode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sleep")
	}
	for _, restart := range []bool{true, false} {
		n, got := listeningNode(t)
		n.jobs, n.wsLastUsed = map[string]context.CancelFunc{}, map[string]time.Time{}
		n.execEnabled, n.sandbox, n.workRoot = true, sandboxOff, t.TempDir()
		spec, _ := json.Marshal(ExecSpec{Argv: []string{"sleep", "30"}})
		run := n.acceptJob(JobDispatch{JobID: "j", Kind: "exec", TimeoutS: 60, Spec: spec})
		done := make(chan struct{})
		go func() { defer close(done); run() }()
		time.Sleep(200 * time.Millisecond)
		if restart {
			n.mu.Lock()
			n.updating, n.restarting = true, true // restartSelfFor
			n.mu.Unlock()
			n.cancelAll()
		} else {
			n.cancelJob("j") // the person's own Stop stays what it is
		}
		<-done
		var res JobResult
		for env := range got {
			if env.Type == "job.result" {
				_ = json.Unmarshal(env.Body, &res)
				break
			}
		}
		if again := res.Error != nil && isNodeProblem(res.Error); again != restart {
			t.Errorf("restart %v: reported as %q (%v)", restart, res.Status, res.Error)
		}
	}
}
