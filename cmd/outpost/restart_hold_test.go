package main

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func holdRig(t *testing.T) *Controller {
	t.Helper()
	c := rolloutRig(t)
	for id := range c.nodes {
		c.nodes[id].Hello.AgentVersion = "9.9.9" // nodes are current: only the controller updates
	}
	c.tasks, c.models = map[string]*Task{}, map[string]*ModelRec{}
	clearOps(c)
	hp, rd := holdPoll, resumeDelay
	holdPoll, resumeDelay = 5*time.Millisecond, 0
	t.Cleanup(func() { holdPoll, resumeDelay = hp, rd })
	return c
}

func holdState(c *Controller) restartHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.restartHold == nil {
		return restartHold{}
	}
	return *c.restartHold
}

func waitHold(t *testing.T, c *Controller, state string) restartHold {
	t.Helper()
	for i := 0; i < 400; i++ {
		// A hold is published as "waiting" a moment before its first list is filled in, so wait for the list too.
		if h := holdState(c); h.State == state && (state != "waiting" || len(h.Waiting) > 0) {
			return h
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the restart never reached %q (now %+v)", state, holdState(c))
	return restartHold{}
}

func TestTransfersListsWhatARestartWouldCut(t *testing.T) {
	c := holdRig(t)
	if got := c.transfers(); len(got) != 0 {
		t.Fatalf("idle controller lists %v", got)
	}
	now := time.Now()
	c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading", BytesDone: 25, BytesTotal: 100}
	c.models["up"] = &ModelRec{Name: "up", Status: "uploading", Source: "upload", lastChunk: now}
	c.models["upold"] = &ModelRec{Name: "upold", Status: "uploading", Source: "upload", lastChunk: now.Add(-time.Hour)} // the page was closed
	c.models["ok"] = &ModelRec{Name: "ok", Status: "ready"}
	c.liveLocked("a").op = &nodeOpView{OpStatus: OpStatus{Op: "model.push", Target: "big", State: "downloading"}, Updated: now}
	c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.load", Target: "big", State: "loading"}, Updated: now}                      // not a transfer
	c.liveLocked("c").op = &nodeOpView{OpStatus: OpStatus{Op: "model.fetch", Target: "old", State: "downloading"}, Updated: now.Add(-time.Hour)} // stale
	c.liveLocked("b").update = &UpdateStatus{State: "downloading", Updated: now}
	got := strings.Join(c.transfers(), "\n")
	for _, want := range []string{"dl downloading to the controller (25%)", "up uploading from a browser", "copying big to node-a", "node-b downloading its update"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"upold", "old", "ok "} {
		if strings.Contains(got, not) {
			t.Errorf("%q should not be listed:\n%s", not, got)
		}
	}
	// A file streaming to a node that nothing above names still holds the restart.
	c.models = map[string]*ModelRec{}
	clearOps(c)
	clearUpdates(c)
	c.serving.Add(1)
	if got := c.transfers(); len(got) != 1 || !strings.Contains(got[0], "1 file being sent") {
		t.Fatalf("serving: %v", got)
	}
	c.serving.Add(-1)
}

func TestHoldWaitsForTransfersThenRestarts(t *testing.T) {
	c := holdRig(t)
	c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading"}
	done := make(chan error, 1)
	go func() { _, err := c.holdForTransfers("update", "9.9.9", false, nil); done <- err }()
	h := waitHold(t, c, "waiting")
	if len(h.Waiting) != 1 || !strings.Contains(h.Waiting[0], "dl") {
		t.Fatalf("waiting for %v", h.Waiting)
	}
	if _, err := c.holdForTransfers("update", "9.9.9", false, nil); err == nil {
		t.Fatal("a second hold started while one waits")
	}
	select {
	case <-done:
		t.Fatal("the hold let the restart through while a download ran")
	case <-time.After(50 * time.Millisecond):
	}
	c.mu.Lock()
	c.models["dl"].Status = "ready"
	c.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if h := holdState(c); h.State != "restarting" {
		t.Fatalf("state %+v", h)
	}
}

func pressHold(t *testing.T, c *Controller, action string) int {
	t.Helper()
	w := httptest.NewRecorder()
	c.handleRestartHold(w, httptest.NewRequest("POST", "/api/controller/restart-hold", strings.NewReader(`{"action":"`+action+`"}`)))
	return w.Code
}

func TestHoldRestartNowAndCancel(t *testing.T) {
	c := holdRig(t)
	if code := pressHold(t, c, "now"); code != 409 {
		t.Fatalf("Restart now with nothing waiting: %d", code)
	}
	c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading"}

	done := make(chan error, 1)
	go func() { _, err := c.holdForTransfers("update", "9.9.9", false, nil); done <- err }()
	waitHold(t, c, "waiting")
	if code := pressHold(t, c, "now"); code != 200 {
		t.Fatalf("Restart now: %d", code)
	}
	if code := pressHold(t, c, "cancel"); code != 409 {
		t.Fatalf("a Cancel after Restart now got through: %d", code)
	}
	if err := <-done; err != nil {
		t.Fatalf("Restart now: %v", err)
	}
	c.mu.Lock()
	h := c.restartHold
	c.mu.Unlock()
	c.endHold(h, "done", "") // what the caller does once the restart is behind it

	go func() { _, err := c.holdForTransfers("update", "9.9.9", false, nil); done <- err }()
	waitHold(t, c, "waiting")
	if code := pressHold(t, c, "cancel"); code != 200 {
		t.Fatalf("Cancel: %d", code)
	}
	c.mu.Lock()
	c.models["dl"].Status = "ready" // finishing right after Cancel must not restart anyway
	c.mu.Unlock()
	if err := <-done; !errors.Is(err, errHoldCancelled) {
		t.Fatalf("Cancel: %v", err)
	}
	if h := holdState(c); h.State != "cancelled" || h.Ended == nil {
		t.Fatalf("state %+v", h)
	}
	if code := pressHold(t, c, "bogus"); code != 400 {
		t.Fatalf("bad action: %d", code)
	}
}

func TestUpdateControllerWaitsForTransfers(t *testing.T) {
	c := holdRig(t)
	var restarts atomic.Int32
	c.restartHook = func(*Release) error { restarts.Add(1); return nil }
	c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading"}
	w := httptest.NewRecorder()
	c.handleUpdateController(w, httptest.NewRequest("POST", "/api/controller/update", nil))
	var res struct {
		Version string   `json:"version"`
		Waiting []string `json:"waiting"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != 200 || res.Version != "9.9.9" || len(res.Waiting) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	waitHold(t, c, "waiting")
	w = httptest.NewRecorder()
	c.handleUpdateController(w, httptest.NewRequest("POST", "/api/controller/update", nil))
	if w.Code != 409 {
		t.Fatalf("a second update while one waits: %d", w.Code)
	}
	if restarts.Load() != 0 {
		t.Fatal("restarted during a download")
	}
	c.mu.Lock()
	c.models["dl"].Status = "ready"
	c.mu.Unlock()
	waitHold(t, c, "done")
	for i := 0; i < 200 && restarts.Load() == 0; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	if n := restarts.Load(); n != 1 {
		t.Fatalf("restarts %d", n)
	}
}

func TestAutoInstallSkipsControllerWhileTransfersRun(t *testing.T) {
	c := holdRig(t)
	restarts := 0
	c.restartHook = func(*Release) error { restarts++; return nil }
	c.models["dl"] = &ModelRec{Name: "dl", Status: "downloading"}
	c.autoInstall()
	if restarts != 0 || holdState(c).State != "" {
		t.Fatalf("automatic install restarted (%d) or waited (%+v) during a download", restarts, holdState(c))
	}
	c.models["dl"].Status = "ready"
	c.autoInstall()
	if restarts != 1 {
		t.Fatalf("restarts %d once the download finished", restarts)
	}
}

func TestPlannedRestartResumesDownloads(t *testing.T) {
	c := holdRig(t)
	// One download cut off by a planned restart (marked), one by a crash (no mark).
	for _, name := range []string{"planned", "crashed"} {
		m := &ModelRec{Name: name, Status: "downloading", Storage: "controller", Share: "gone", HFFiles: []string{"x.gguf"}}
		c.models[name] = m
		c.saveModelLocked(m)
	}
	c.mu.Lock()
	delete(c.models, "crashed") // not running in this process: prepareRestart does not mark it
	c.mu.Unlock()
	c.markDownloadsForResume()
	b, _ := os.ReadFile(filepath.Join(c.modelsStoreDir(), "planned", "model.json"))
	if !strings.Contains(string(b), `"resume_on_start": true`) {
		t.Fatalf("not marked: %s", b)
	}
	c.loadModels()
	for i := 0; i < 200; i++ {
		c.mu.Lock()
		st := c.models["planned"].Status
		c.mu.Unlock()
		if st != "paused" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Let the resumed run finish before the test's temporary folder is removed: it still writes model.json,
	// which made TempDir's clean-up fail on macOS ("directory not empty", lab-macos run 262).
	c.mu.Lock()
	run := c.models["planned"].running
	c.mu.Unlock()
	if run != nil {
		select {
		case <-run:
		case <-time.After(10 * time.Second):
			t.Fatal("the resumed download did not finish")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// The resumed run fails at once here (its network folder is gone), which shows it ran.
	if p := c.models["planned"]; p.Status == "paused" || p.ResumeOnStart {
		t.Fatalf("planned: %+v", p)
	}
	if cr := c.models["crashed"]; cr.Status != "paused" || !strings.Contains(cr.Error, "click Resume") {
		t.Fatalf("crashed: %+v", cr)
	}
}

func TestHoldWaitsForTasksWhenAsked(t *testing.T) {
	c := holdRig(t)
	c.tasks["t1"] = &Task{ID: "t1", Status: "running"}
	done := make(chan error, 1)
	go func() { _, err := c.holdForTransfers("update everything", "9.9.9", true, nil); done <- err }()
	h := waitHold(t, c, "waiting")
	if len(h.Waiting) != 1 || h.Waiting[0] != "running tasks" {
		t.Fatalf("waiting for %v", h.Waiting)
	}
	c.tasks["t1"].mu.Lock()
	c.tasks["t1"].Status = "succeeded"
	c.tasks["t1"].mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Updating the controller alone in the middle of an update of the nodes would end that one without a word.
func TestControllerIsNotUpdatedWhileNodesAre(t *testing.T) {
	c := holdRig(t)
	restarts := 0
	c.restartHook = func(*Release) error { restarts++; return nil }
	c.rollout = &rolloutState{State: "checking", Started: time.Now(), Rest: 2}
	w := httptest.NewRecorder()
	c.handleUpdateController(w, httptest.NewRequest("POST", "/", nil))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "nodes are being updated") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	// The same when the update of the nodes began while the controller waited for transfers.
	if err := c.updateControllerHeld(c.releases[thisPlatform()], "update"); err == nil || restarts != 0 {
		t.Errorf("%v, %d restarts", err, restarts)
	}
	if h := holdState(c); h.State != "failed" || h.Ended == nil || !strings.Contains(h.Text, "nodes are being updated") {
		t.Errorf("the page says %+v", h)
	}
	now := time.Now()
	c.rollout.Ended = &now
	if err := c.updateControllerHeld(c.releases[thisPlatform()], "update"); err != nil || restarts != 1 {
		t.Errorf("afterwards: %v, %d restarts", err, restarts)
	}
}
