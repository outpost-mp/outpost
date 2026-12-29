package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A look-up of the compatible builds that failed does not mean that there are none.
func TestFailedCompatLookUpIsNotNone(t *testing.T) {
	var broken atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, llamaDefaultRepo):
			fmt.Fprint(w, `[{"tag_name":"b9"}]`)
		case broken.Load():
			http.Error(w, "no", 502)
		default:
			fmt.Fprint(w, `[{"tag_name":"llama-compat-b9","assets":[{"name":"llama-b9-bin-ubuntu22-arm64.tar.gz","size":1,"browser_download_url":"https://example.invalid/c"}]}]`)
		}
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c := &Controller{rtCache: &runtimeCache{}}
	has := func(what string, force, want bool) {
		t.Helper()
		rels, err := c.latestReleases(context.Background(), force)
		if err != nil {
			t.Fatal(err)
		}
		if name, _, _ := assetFor(rels, "linux-arm64-cpu-compat", "b9"); (name != "") != want {
			t.Errorf("%s: compatible build %q", what, name)
		}
	}
	broken.Store(true)
	has("never looked up", false, false)
	has("just failed", false, false)
	broken.Store(false)
	has("not asked again at once", false, false)
	c.rtCache.checked = c.rtCache.checked.Add(-compatRetryWait) // ten minutes later
	has("asked again soon", false, true)
	broken.Store(true)
	has("failed after it had worked", true, true)
	c.rtCache.checked = c.rtCache.checked.Add(-compatRetryWait)
	broken.Store(false)
	has("and again", false, true)
	c.rtCache.checked = c.rtCache.checked.Add(-compatRetryWait)
	broken.Store(true)
	has("a good list lasts its hour", false, true)
	if time.Since(c.rtCache.checked) < compatRetryWait {
		t.Error("the good list was fetched again too early")
	}
}

// The short call that proves a trial build can fail for reasons that say nothing about the build. Rejecting it is for good.
func TestTrialIsNotRejectedForOtherReasons(t *testing.T) {
	r, w, ready3 := trialRetryWait, trialReportWait, trialReadyWait
	trialRetryWait, trialReportWait = time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { trialRetryWait, trialReportWait = r, w })
	fail := func(code string) *JobResult {
		return &JobResult{Status: "failed", Error: errf(code, true, "it did not work")}
	}
	ready := Heartbeat{LoadedModel: "m", InferenceRdy: true}
	crashed := Heartbeat{LoadedModel: "m", ServerCrashes: 1, LastCrash: "m: signal: segmentation fault"}
	noRoom := Heartbeat{LoadedModel: "m", ServerCrashes: 1, LastCrash: "m: signal: killed"}
	other := Heartbeat{LoadedModel: "m2", InferenceRdy: true}
	for _, tc := range []struct {
		name     string
		answer   *JobResult
		next     *Heartbeat
		rejected bool
	}{
		{"it hangs", &JobResult{Status: "timed_out"}, nil, true},
		{"out of time, and the model is gone", &JobResult{Status: "timed_out"}, &Heartbeat{}, false},
		{"the node was busy", fail("busy"), nil, false},
		{"the node went away", fail("lost"), nil, false},
		{"another model", fail("model_missing"), nil, false},
		{"the model was unloaded", fail("inference_unavailable"), &Heartbeat{}, false},
		{"the model was replaced", fail("inference_unavailable"), &other, false},
		{"the server ran out of memory", fail("inference_unavailable"), &noRoom, false},
		{"the server crashed", fail("inference_unavailable"), &crashed, true},
		{"it stops in the middle of the answer", fail("inference_unavailable"), &ready, true},
		{"a bad answer", fail("inference_failed"), nil, true},
		{"the server hung", fail("model_hung"), nil, true},
	} {
		c := trialFixtureCalls(t, func(c *Controller, call int) *JobResult {
			if tc.next != nil && call == 1 { // what the node says next, after the call has failed
				hb := *tc.next
				hb.recv = time.Now().Add(time.Hour)
				c.liveLocked("a").hb = &hb
			}
			return tc.answer
		})
		if tc.name == "out of time, and the model is gone" { // the second try finds no model to ask: not three minutes of waiting
			trialReadyWait = time.Millisecond
		}
		c.proveTrial("a")
		trialReadyWait = ready3
		c.rtCache.stMu.Lock()
		st := c.rtCache.st
		c.rtCache.stMu.Unlock()
		if got := st.Failed["b300"] != ""; got != tc.rejected || !st.Proven.IsZero() || (st.Trial == "b300") == tc.rejected {
			t.Errorf("%s: %+v", tc.name, st)
		}
	}

	// A call that ran out of time is made again.
	late := &JobResult{Status: "timed_out"}
	c := trialFixtureCalls(t, func(_ *Controller, call int) *JobResult {
		if call < 3 {
			return late
		}
		return &JobResult{Status: "succeeded", Output: json.RawMessage(`{"text":"OK"}`)}
	})
	c.proveTrial("a")
	if c.rtCache.st.Proven.IsZero() {
		t.Error("the third call was answered, but the trial is not proven")
	}

	// Calls that waited behind other work say nothing.
	c = trialFixture(t, late)
	c.jobs["other"] = &JobRec{NodeID: "a", Status: "running", Command: "chat"}
	c.proveTrial("a")
	if st := c.rtCache.st; st.Trial != "b300" || !st.Proven.IsZero() || len(st.Failed) != 0 {
		t.Errorf("on a busy node: %+v", st)
	}
}

// A rollback that could not be sent leaves the node on its version, so that version is not held back either.
func TestRollbackNotSentHoldsNothing(t *testing.T) {
	press := func(before string, meanwhile func(c *Controller)) *Controller {
		t.Helper()
		c := updateController(t)
		c.nodes["n"].Hello = &Hello{OS: "linux", Arch: "amd64", AgentVersion: "1.2.0", RollbackTo: "1.1.0"}
		c.settings.GitHubHoldVersion = before
		c.rollout = &rolloutState{State: "rolling"}
		recordingNode(t, c, "n")
		c.mu.Lock()
		nc := c.peekLiveLocked("n").conn
		c.mu.Unlock()
		nc.conn.CloseNow()
		if meanwhile != nil {
			c.mu.Lock()
			h := c.holdForRollbackLocked("1.2.0")
			meanwhile(c)
			c.mu.Unlock()
			c.unholdRollback(h)
			return c
		}
		if code, body := callNode(c.handleRollbackNode, "n", ""); code != 502 {
			t.Fatalf("HTTP %d %s", code, body)
		}
		return c
	}
	for _, before := range []string{"", "1.0.5", "1.2.0", "1.3.0"} {
		if c := press(before, nil); c.settings.GitHubHoldVersion != before || c.rollout.wentBack != "" {
			t.Errorf("held %q before, %q after; the rollout stops for %q", before, c.settings.GitHubHoldVersion, c.rollout.wentBack)
		}
	}
	c := press("", func(c *Controller) { c.holdAfterRollbackLocked("1.2.0") }) // another node left it at the same time
	if c.settings.GitHubHoldVersion != "1.2.0" || c.rollout.wentBack != "1.2.0" {
		t.Errorf("another node's rollback was forgotten: %q %q", c.settings.GitHubHoldVersion, c.rollout.wentBack)
	}
}

// A periodic check that finds another one running did not check anything: it is due again at once, not at the next interval.
func TestPeriodicCheckBesideAnotherIsStillDue(t *testing.T) {
	c := updateController(t)
	c.ghState.Busy = "checking"
	if checked, _ := c.ghPeriodic(); checked {
		t.Error("counted as a check")
	}
	c.settings.GitHubUpdatesOff = true
	if checked, _ := c.ghPeriodic(); !checked {
		t.Error("checks that are off need no other try")
	}
	c.settings.GitHubUpdatesOff, c.ghState.Busy = false, ""
	t.Setenv("OUTPOST_GITHUB_API", deadURL())
	if checked, unreached := c.ghPeriodic(); !checked || !unreached {
		t.Errorf("without a connection: checked %v, unreached %v", checked, unreached)
	}
}
