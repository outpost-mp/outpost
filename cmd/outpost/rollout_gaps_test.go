package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests added after breaking one-node-first updates, Update everything and the wait for transfers on purpose
// (docs/roadmap/mutation-testing.md, fifth round).

// answeringNode connects a node that answers each job with what answer returns.
func answeringNode(t *testing.T, c *Controller, id string, answer func(JobDispatch) JobResult) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			var jd JobDispatch
			if json.Unmarshal(b, &env) != nil || env.Type != "job.dispatch" || json.Unmarshal(env.Body, &jd) != nil {
				continue
			}
			res := answer(jd)
			res.JobID = jd.JobID
			body, _ := json.Marshal(res)
			c.handleNodeMessage(id, &Envelope{Type: "job.result", Body: body})
		}
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	c.mu.Lock()
	c.liveLocked(id).conn = &nodeConn{conn: conn, addr: "192.0.2.10:5000"}
	c.mu.Unlock()
}

// ownerTold waits for a message to the owner about this event.
func ownerTold(t *testing.T, c *Controller, event string) Notification {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		c.nt.mu.Lock()
		i := slices.IndexFunc(c.nt.recent, func(n Notification) bool { return n.Event == event })
		if i >= 0 {
			defer c.nt.mu.Unlock()
			return c.nt.recent[i]
		}
		c.nt.mu.Unlock()
	}
	t.Fatalf("nobody was told about %q", event)
	return Notification{}
}

// Which node goes first: one that is idle and can be checked. A paused one only when there is no other.
func TestWhichNodeIsUpdatedFirst(t *testing.T) {
	c := rolloutRig(t)
	for _, id := range []string{"idle", "exec", "model", "both", "busy", "paused"} {
		c.nodes[id] = &NodeRec{ID: id, Name: id, ExecEnabled: id == "exec" || id == "both" || id == "busy" || id == "paused"}
		c.liveLocked(id).hb = &Heartbeat{Paused: id == "paused"}
		if id == "model" || id == "both" || id == "busy" || id == "paused" {
			changeReportLocked(c, id, func(hb *Heartbeat) { hb.LoadedModel = "m" })
		}
	}
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "busy", Status: "running"}
	got := c.rankCanariesLocked([]string{"paused", "busy", "idle", "gone", "exec", "model", "both", "a"})
	if want := []string{"both", "model", "exec", "idle", "a", "busy", "paused"}; !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}

// A system on which no first node could start: its other nodes are left alone, because nothing has tried that build.
func TestRolloutLeavesASystemAloneThatNothingTried(t *testing.T) {
	c := rolloutMixedRig(t)
	c.jobs["j1"] = &JobRec{ID: "j1", NodeID: "w1", Status: "running"}
	c.jobs["j2"] = &JobRec{ID: "j2", NodeID: "w2", Status: "running"}
	if _, err := c.startRollout([]string{"a", "b", "w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	text, rest := c.rollout.Text, c.rollout.Rest
	delete(c.jobs, "j1") // free by now, and still not updated
	delete(c.jobs, "j2")
	c.nodes["a"].Hello.AgentVersion = "9.9.9"
	c.mu.Unlock()
	if rest != 1 || !strings.Contains(text, "Updating node-a first") || !strings.Contains(text, "Not started: windows-amd64") || !strings.Contains(text, "running jobs") {
		t.Errorf("rest %d, text %q", rest, text)
	}
	for i := 0; i < 500; i++ { // node-b's turn comes: it takes the update and is back
		c.mu.Lock()
		sent := c.peekLiveLocked("b").update != nil
		if sent {
			c.nodes["b"].Hello.AgentVersion = "9.9.9"
		}
		c.mu.Unlock()
		if sent {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r := waitRollout(t, c); r.State != "done" || !strings.Contains(r.Text, "node-a passed the check on v9.9.9; 1 other node updated after that.") || !strings.Contains(r.Text, "Not updated: windows-amd64") {
		t.Errorf("%s: %s", r.State, r.Text)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("b").update == nil || c.peekLiveLocked("w1").update != nil || c.peekLiveLocked("w2").update != nil {
		t.Errorf("updates sent: %v", updatesView(c))
	}
}

// When no first update can start, nothing is updated, the reasons are given and the page keeps the last run.
func TestRolloutThatCannotStart(t *testing.T) {
	c := rolloutRig(t)
	last := &rolloutState{State: "done", Text: "last week", Started: time.Now(), Ended: new(time.Time)}
	c.rollout = last
	for _, id := range []string{"a", "b"} {
		c.jobs[id] = &JobRec{ID: id, NodeID: id, Status: "running"}
	}
	if _, err := c.startRollout([]string{"a", "b"}); err == nil || !strings.Contains(err.Error(), "running jobs") {
		t.Errorf("all busy: %v", err)
	}
	if c.rollout != last {
		t.Errorf("the page shows %+v", c.rollout)
	}
	c.nodes["a"].Hello = nil // never connected
	if _, err := c.startRollout([]string{"a", "gone"}); err == nil || c.rollout != last {
		t.Errorf("only nodes that cannot be updated: %v, %+v", err, c.rollout)
	}
	if len(updatesView(c)) != 0 {
		t.Errorf("updates sent: %v", updatesView(c))
	}
}

// The check of a first node really asks its model and runs a command, and one wrong answer is enough to stop.
func TestFirstNodeCheck(t *testing.T) {
	c := rolloutRig(t)
	rolloutCallWait = 20 * time.Second // restored by rolloutRig
	var modelFails, execFails atomic.Bool
	var models, commands atomic.Int32
	answeringNode(t, c, "a", func(jd JobDispatch) JobResult {
		if jd.Kind == "exec" {
			commands.Add(1)
			out, _ := json.Marshal(ExecOutput{ExitCode: map[bool]int{true: 3}[execFails.Load()]})
			return JobResult{Status: "succeeded", Output: out}
		}
		models.Add(1)
		if modelFails.Load() {
			return JobResult{Status: "failed", Error: &ErrInfo{Code: "x", Message: "no answer in it"}}
		}
		out, _ := json.Marshal(InferenceOutput{Text: "OK"})
		return JobResult{Status: "succeeded", Output: out}
	})
	since := time.Now().Add(-time.Second)
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true, recv: time.Now()}
	if err := c.checkCanary("a", true, true, since); err != nil || models.Load() != 1 || commands.Load() != 1 {
		t.Fatalf("a healthy node: %v, %d model calls, %d commands", err, models.Load(), commands.Load())
	}
	if err := c.checkCanary("a", false, false, since); err != nil || models.Load() != 1 || commands.Load() != 1 {
		t.Errorf("nothing to check: %v, %d model calls, %d commands", err, models.Load(), commands.Load())
	}
	execFails.Store(true)
	if err := c.checkCanary("a", true, true, since); err == nil || !strings.Contains(err.Error(), "running a command failed") {
		t.Errorf("a command that fails: %v", err)
	}
	execFails.Store(false)
	modelFails.Store(true)
	if err := c.checkCanary("a", true, true, since); err == nil || !strings.Contains(err.Error(), "a model call failed") {
		t.Errorf("a model that does not answer: %v", err)
	}
}

// A failed check rolls the node back, holds the version, stops the others and tells the owner.
func TestFailedFirstNodeIsReported(t *testing.T) {
	c := rolloutRig(t)
	rolloutCallWait = 20 * time.Second // restored by rolloutRig
	c.nodes["a"].ExecEnabled = true
	answeringNode(t, c, "a", func(JobDispatch) JobResult {
		return JobResult{Status: "failed", Error: &ErrInfo{Code: "x", Message: "broken"}}
	})
	if _, err := c.startRollout([]string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9"
	c.mu.Unlock()
	r := waitRollout(t, c)
	if r.State != "failed" || !strings.Contains(r.Text, "Not updated: the other 2 nodes.") || !strings.Contains(r.Text, "broken") {
		t.Errorf("%s: %s", r.State, r.Text)
	}
	if n := ownerTold(t, c, "update_failed"); n.Message != r.Text {
		t.Errorf("told %q", n.Message)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.peekLiveLocked("a").update; u == nil || u.Version != "0.7.3" || u.State != "sent" {
		t.Errorf("the page does not show the rollback: %+v", u)
	}
}

func TestRollBackOfAFirstNode(t *testing.T) {
	c := rolloutRig(t)
	if s := c.rollBackCanary("a", "9.9.9"); s != "It is being rolled back to v0.7.3." {
		t.Errorf("%q", s)
	}
	c.nodes["b"].Hello.RollbackTo = ""
	if s := c.rollBackCanary("b", "9.9.9"); !strings.Contains(s, "could not be rolled back automatically") || c.peekLiveLocked("b").update != nil {
		t.Errorf("no older version: %q, %+v", s, c.peekLiveLocked("b").update)
	}
	c.peekLiveLocked("c").conn.conn.CloseNow()
	if s := c.rollBackCanary("c", "9.9.9"); !strings.Contains(s, "Rolling it back failed") {
		t.Errorf("a dead connection: %q", s)
	}
	c.peekLiveLocked("a").conn = nil
	if s := c.rollBackCanary("a", "9.9.9"); !strings.Contains(s, "could not be rolled back automatically") {
		t.Errorf("offline: %q", s)
	}
	if c.settings.GitHubHoldVersion != "9.9.9" {
		t.Error("automatic install would install the bad version again")
	}
}

// What ends the wait for a first node, and whether it says something about the build.
func TestWaitForTheFirstNode(t *testing.T) {
	c := rolloutRig(t)
	rolloutBackWait = 50 * time.Millisecond // restored by rolloutRig
	if tried, err := c.waitCanaryBack("a", "9.9.9"); tried || err == nil || !strings.Contains(err.Error(), "no answer after") {
		t.Errorf("never came back: %v %v", tried, err)
	}
	rolloutBackWait = time.Second // the wait must look at least once, on a busy machine too
	c.liveLocked("a").update = &UpdateStatus{State: "restarting"}
	if tried, err := c.waitCanaryBack("a", "9.9.9"); !tried || err == nil {
		t.Errorf("gone after it restarted: %v %v", tried, err)
	}
	if _, err := c.waitCanaryBack("nobody", "9.9.9"); err == nil || !strings.Contains(err.Error(), "removed") {
		t.Errorf("removed: %v", err)
	}
	c.nodes["b"].Hello.AgentVersion = "9.9.9"
	c.peekLiveLocked("b").conn = nil
	if _, err := c.waitCanaryBack("b", "9.9.9"); err == nil {
		t.Error("a node that is not connected counts as back")
	}
}

// Update everything stops, with the reason and a message to the owner, when it cannot go on as it was tested.
func TestUpdateEverythingAfterTheNodes(t *testing.T) {
	ran := func(c *Controller, sum string) {
		now := time.Now()
		c.rollout = &rolloutState{State: "done", Started: now, Ended: &now, tested: map[string]string{thisPlatform(): sum}}
	}
	for _, tc := range []struct {
		name  string
		set   func(c *Controller)
		press string // on the wait for transfers
		state string
		text  string
		tell  bool
	}{
		{"a newer build came in during the nodes' updates", func(c *Controller) {
			c.releases[thisPlatform()].SHA256 = "new"
			ran(c, "tested")
		}, "", "failed", "a newer release replaced the tested one", true},
		{"a newer build came in during the wait", func(c *Controller) {
			c.releases[thisPlatform()].SHA256 = "tested"
			ran(c, "tested")
			c.models = map[string]*ModelRec{"dl": {Name: "dl", Status: "downloading"}}
		}, "swap", "failed", "a newer release replaced the tested one", true},
		{"the release went away during the wait", func(c *Controller) {
			c.releases[thisPlatform()].SHA256 = "tested"
			ran(c, "tested")
			c.models = map[string]*ModelRec{"dl": {Name: "dl", Status: "downloading"}}
		}, "remove", "done", "already current", false},
		{"Cancel", func(c *Controller) {
			c.releases[thisPlatform()].SHA256 = "tested"
			ran(c, "tested")
			c.models = map[string]*ModelRec{"dl": {Name: "dl", Status: "downloading"}}
		}, "cancel", "done", "the controller restart was cancelled", false},
	} {
		c, restarts := everythingRig(t)
		tc.set(c)
		c.everything = &everythingState{State: "nodes", Started: time.Now()}
		go c.runEverything(c.rollout, []string{"a"}, true)
		if tc.press != "" {
			waitHold(t, c, "waiting")
			if e := func() everythingState { c.mu.Lock(); defer c.mu.Unlock(); return *c.everything }(); e.Ended != nil {
				t.Errorf("%s: ended before the transfer did: %+v", tc.name, e)
			}
			c.mu.Lock()
			switch tc.press {
			case "swap":
				c.releases[thisPlatform()] = &Release{Platform: thisPlatform(), Version: "9.9.10", SHA256: "new"}
				c.models["dl"].Status = "ready"
			case "remove":
				delete(c.releases, thisPlatform())
				c.models["dl"].Status = "ready"
			}
			c.mu.Unlock()
			if tc.press == "cancel" {
				pressHold(t, c, "cancel")
			}
		}
		e := waitEverything(t, c)
		if e.State != tc.state || !strings.Contains(e.Text, tc.text) || *restarts != 0 {
			t.Errorf("%s: %s %q, %d restarts", tc.name, e.State, e.Text, *restarts)
		}
		if tc.tell {
			ownerTold(t, c, "update_failed")
		}
		c.mu.Lock()
		held := c.restartHold.active()
		told := len(c.nt.recent)
		c.mu.Unlock()
		if held {
			t.Errorf("%s: the restart is still held, so the next update would be refused", tc.name)
		}
		if !tc.tell && told != 0 {
			t.Errorf("%s: the owner was told of a failure", tc.name)
		}
	}
}

func TestUpdateEverythingButton(t *testing.T) {
	c, _ := everythingRig(t)
	press := func() (int, string) {
		w := httptest.NewRecorder()
		c.handleUpdateEverything(w, httptest.NewRequest("POST", "/", nil))
		return w.Code, w.Body.String()
	}
	if code, body := press(); code != 200 || !strings.Contains(body, `"nodes":3`) || !strings.Contains(body, `"canary":"node-a"`) || !strings.Contains(body, `"controller":true`) {
		t.Errorf("%d %s", code, body)
	}
	if code, body := press(); code != 409 || !strings.Contains(body, "already running") {
		t.Errorf("a second press: %d %s", code, body)
	}
	c.mu.Lock()
	c.liveLocked("a").update = &UpdateStatus{State: "failed", Error: "enough"}
	c.mu.Unlock()
	waitEverything(t, c)
}

// What counts as a transfer that a restart would cut off, at the edges.
func TestWhatHoldsARestart(t *testing.T) {
	c := holdRig(t)
	now := time.Now()
	c.models = map[string]*ModelRec{
		"net": {Name: "net", Status: "downloading", Share: "nas"},
		"up":  {Name: "up", Status: "uploading", Source: "upload", uploading: true, lastChunk: now.Add(-time.Hour)}, // a chunk is on its way now
		"hf":  {Name: "hf", Status: "uploading", Source: "hf", lastChunk: now},
	}
	c.liveLocked("a").op = &nodeOpView{OpStatus: OpStatus{Op: "runtime", Target: "b1", State: "preparing"}, Updated: now}
	c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.push", Target: "big", State: "done"}, Updated: now}
	c.liveLocked("gone").op = &nodeOpView{OpStatus: OpStatus{Op: "model.push", Target: "big", State: "downloading"}, Updated: now} // offline
	c.liveLocked("a").update = &UpdateStatus{State: "installing", Updated: now.Add(-time.Hour)}                                    // forgotten
	c.liveLocked("b").update = &UpdateStatus{State: "installing", Updated: now}
	c.liveLocked("c").update = &UpdateStatus{State: "restarting", Updated: now} // has its file already
	c.liveLocked("gone").update = &UpdateStatus{State: "downloading", Updated: now}
	want := []string{"net downloading to a network folder", "node-b downloading its update", "sending llama.cpp b1 to node-a", "up uploading from a browser"}
	if got := c.transfers(); !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
	c.models = nil
	clearOps(c)
	clearUpdates(c)
	// Files on their way through the web server are counted for exactly as long as they take.
	var during []string
	h := c.counting(&c.serving, func(http.ResponseWriter, *http.Request) { during = c.transfers() })
	h(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	if len(during) != 1 || !strings.Contains(during[0], "1 file being sent") || len(c.transfers()) != 0 {
		t.Errorf("during %q, after %q", during, c.transfers())
	}
	h = c.counting(&c.relUploads, func(http.ResponseWriter, *http.Request) { during = c.transfers() })
	h(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil))
	if !slices.Equal(during, []string{"a release upload"}) || len(c.transfers()) != 0 {
		t.Errorf("during an upload %q, after %q", during, c.transfers())
	}
}

// Downloads that a planned restart cut off go on by themselves, except where a person or a crash loop says otherwise.
func TestResumeAfterARestart(t *testing.T) {
	c := holdRig(t)
	old := resumeDelay
	resumeDelay = 0
	t.Cleanup(func() { resumeDelay = old })
	m := &ModelRec{Name: "m", Status: "ready"}
	c.models["m"] = m
	if c.resumeAfterRestart(m); m.Status != "ready" {
		t.Errorf("a download that a person already finished: %s", m.Status)
	}
	m.Status = "paused"
	delete(c.models, "m")
	if c.resumeAfterRestart(m); m.Status != "paused" || m.Error != "" {
		t.Errorf("a removed model: %+v", m)
	}
	c.models["m"], c.safeMode = m, true
	if c.resumeAfterRestart(m); m.Status != "paused" || !strings.Contains(m.Error, "click Resume") {
		t.Errorf("in safe mode: %+v", m)
	}
	// A restart that did not happen takes its marks back, on disk too.
	c.models = map[string]*ModelRec{"dl": {Name: "dl", Status: "downloading"}, "direct": {Name: "direct", Status: "downloading", Storage: "direct"}}
	c.markDownloadsForResume()
	if !c.models["dl"].ResumeOnStart || c.models["direct"].ResumeOnStart {
		t.Errorf("marked: dl %v, direct to a node %v", c.models["dl"].ResumeOnStart, c.models["direct"].ResumeOnStart)
	}
	c.clearResumeMarks()
	c.models = map[string]*ModelRec{}
	c.loadModels()
	if r := c.models["dl"]; r == nil || r.ResumeOnStart || !strings.Contains(r.Error, "click Resume") {
		t.Errorf("after a later crash: %+v", r)
	}
}

// While tasks run, the page says that this is what it waits for.
func TestHoldNamesTasks(t *testing.T) {
	c := holdRig(t)
	c.tasks = map[string]*Task{"t": {ID: "t", Status: "running"}}
	done := make(chan error, 1)
	go func() { _, err := c.holdForTransfers("update", "9.9.9", true, nil); done <- err }()
	if h := waitHold(t, c, "waiting"); h.Text != "Waiting for running tasks to finish before restarting the controller" {
		t.Errorf("%q", h.Text)
	}
	pressHold(t, c, "cancel")
	if err := <-done; !errors.Is(err, errHoldCancelled) {
		t.Errorf("%v", err)
	}
	// Update controller alone does not wait for tasks: they go on after the restart.
	if _, err := c.holdForTransfers("update", "9.9.9", false, nil); err != nil {
		t.Errorf("%v", err)
	}
}

// A laptop that was unplugged while it updated, or a node that a game took over, refuses the check. The controller may
// still hold the report from before the restart, so it asks; the refusal says nothing about the build.
func TestCheckRefusedByARestingNodeIsNoVerdict(t *testing.T) {
	c := rolloutRig(t)
	rolloutCallWait = 20 * time.Second // restored by rolloutRig
	code, onCall := "busy", func() {}
	var mu sync.Mutex
	answeringNode(t, c, "a", func(JobDispatch) JobResult {
		mu.Lock()
		defer mu.Unlock()
		onCall()
		return JobResult{Status: "failed", Error: &ErrInfo{Code: code, Message: "refused"}}
	})
	since := time.Now().Add(-time.Second)
	set := func(hb Heartbeat) {
		hb.LoadedModel, hb.recv = "m", time.Now()
		c.mu.Lock()
		c.liveLocked("a").hb = &hb
		c.mu.Unlock()
	}
	try := func(refusal string, then *Heartbeat, model, exec bool) error {
		set(Heartbeat{InferenceRdy: true})
		mu.Lock()
		code, onCall = refusal, func() {
			if then != nil {
				set(*then)
			}
		}
		mu.Unlock()
		return c.checkCanary("a", model, exec, since)
	}
	if err := try("busy", nil, true, true); err != nil {
		t.Errorf("the node said it takes no work: %v", err)
	}
	if err := try("x", &Heartbeat{Paused: true}, true, true); err != nil {
		t.Errorf("paused during the check: %v", err)
	}
	if err := try("x", &Heartbeat{GPUYielding: true}, true, false); err != nil {
		t.Errorf("a game began during the model call: %v", err)
	}
	if err := try("x", &Heartbeat{GPUYielding: true}, false, true); err == nil {
		t.Error("a game is no excuse for a command that fails")
	}
	if err := try("x", nil, true, false); err == nil {
		t.Error("a model call that fails on a working node must count")
	}
}

// A node may take far longer than a quarter of an hour to load a big model again (loadLimit). The check waits as long,
// or a slow disk looks like a bad build: rolled back and held.
func TestCheckWaitsForABigModel(t *testing.T) {
	c := rolloutRig(t)
	const gib = int64(1) << 30
	on := true
	c.settings.PoolingEnabled = &on
	c.models = map[string]*ModelRec{"big": {Name: "big", Files: []ModelFile{{Bytes: 90 * gib}}}, "draft": {Name: "draft", Files: []ModelFile{{Bytes: 3 * gib}}}}
	c.liveLocked("a").hb = &Heartbeat{}
	c.liveLocked("b").hb = &Heartbeat{LoadedModel: "big"}
	c.liveLocked("c").hb = &Heartbeat{LoadedModel: "small"}
	for name, want := range map[string]struct {
		prefs *ModelLoad
		pool  []string
		extra time.Duration
	}{
		"saved settings": {&ModelLoad{Name: "big"}, nil, 30 * time.Minute},
		"with a draft":   {&ModelLoad{Name: "big", Draft: "draft"}, nil, 31 * time.Minute},
		"pooled":         {&ModelLoad{Name: "big"}, []string{"b"}, time.Hour},
		"nothing":        {nil, nil, 0},
	} {
		c.nodes["a"].LoadPrefs, c.nodes["a"].Pool = want.prefs, want.pool
		if got := c.reloadWait("a") - rolloutModelWait; got != want.extra {
			t.Errorf("%s: %s more, want %s", name, got, want.extra)
		}
	}
	if got := c.reloadWait("b") - rolloutModelWait; got != 30*time.Minute {
		t.Errorf("loaded by hand on the node: %s more", got)
	}
	run := &rolloutRun{touched: map[string]bool{"b": true, "c": true}, serves: map[string]string{"b": "big", "c": "small"}}
	if got := c.copiesBackWait(run) - rolloutModelWait; got != 30*time.Minute {
		t.Errorf("a wave waits %s more, want what the slowest model needs", got)
	}
	setReadyLocked(c, "b", true)
	if got := c.copiesBackWait(run) - rolloutModelWait; got != 0 {
		t.Errorf("a wave waits %s more for a model that is back", got)
	}
	if rolloutModelWait < readyLimit {
		t.Errorf("the check gives up after %s, before the node does (%s)", rolloutModelWait, readyLimit)
	}
}

// A load that failed for good is not given the time of a slow one: the bad build must go back soon.
func TestCheckDoesNotWaitForAFailedLoad(t *testing.T) {
	c := rolloutRig(t)
	w := rolloutModelWait
	rolloutModelWait = 300 * time.Millisecond
	t.Cleanup(func() { rolloutModelWait = w })
	c.models = map[string]*ModelRec{"big": {Name: "big", Files: []ModelFile{{Bytes: 90 << 30}}}}
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "big"}
	c.liveLocked("a").hb = &Heartbeat{LlamaError: "llama-server ended", recv: time.Now()}
	done := make(chan error, 1)
	go func() { done <- c.checkCanaryModel("a", time.Now().Add(-time.Second)) }()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, errStillLoading) {
			t.Errorf("a failed load: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("still waiting for a load that has failed")
	}
}

// A node that is removed while it is being checked says nothing about the version: no hold. As a first node it still stops
// the rollout, because nothing vouches for the build. One that goes offline and stays away may have been killed by the
// build: that stops the rollout and holds the version, or every automatic check would take one more node down.
func TestNodeThatLeavesDuringItsCheck(t *testing.T) {
	leave := func(c *Controller, id, how string) { // c.mu held
		c.liveLocked(id).conn = nil
		if how == "removed" {
			delete(c.nodes, id)
			delete(c.lives, id)
		}
	}
	shortWait := func(t *testing.T) {
		old := poolMateWait
		poolMateWait = 200 * time.Millisecond
		t.Cleanup(func() { poolMateWait = old })
	}
	for how, why := range map[string]string{"offline": "went offline while v9.9.9 was being checked", "removed": "it was removed"} {
		hold, later, laterWhy := "", "done", why+" during its check"
		if how == "offline" {
			hold, later, laterWhy = "9.9.9", "failed", why
		}
		t.Run("first node "+how, func(t *testing.T) {
			c := rolloutRig(t)
			shortWait(t)
			c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true, recv: time.Now()}
			if first, err := c.startRollout([]string{"a", "b", "c"}); err != nil || first != "a" {
				t.Fatal(first, err)
			}
			c.mu.Lock()
			c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", recv: time.Now()} // still loading
			c.nodes["a"].Hello.AgentVersion = "9.9.9"
			c.mu.Unlock()
			waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.rollout.State == "checking" })
			c.mu.Lock()
			leave(c, "a", how)
			c.mu.Unlock()
			r := waitRollout(t, c)
			c.mu.Lock()
			defer c.mu.Unlock()
			if r.State != "failed" || !strings.Contains(r.Text, why) || c.settings.GitHubHoldVersion != hold {
				t.Errorf("held %q; %s: %s", c.settings.GitHubHoldVersion, r.State, r.Text)
			}
			if c.peekLiveLocked("b").update != nil {
				t.Error("the others were updated although nothing passed the check")
			}
		})
		t.Run("later node "+how, func(t *testing.T) {
			c := rolloutRig(t)
			shortWait(t)
			c.nodes["b"].ExecEnabled = false
			c.nodes["c"].ExecEnabled = false
			if _, err := c.startRollout([]string{"a", "b", "c"}); err != nil {
				t.Fatal(err)
			}
			c.mu.Lock()
			c.nodes["b"].ExecEnabled = true // checked with a command
			c.nodes["a"].Hello.AgentVersion = "9.9.9"
			c.mu.Unlock()
			waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.peekLiveLocked("b").update != nil })
			c.mu.Lock()
			c.nodes["b"].Hello.AgentVersion, c.nodes["c"].Hello.AgentVersion = "9.9.9", "9.9.9"
			c.mu.Unlock()
			waitFor(t, func() bool {
				c.mu.Lock()
				defer c.mu.Unlock()
				for _, j := range c.jobs {
					if j.NodeID == "b" {
						leave(c, "b", how)
						c.finishJobLocked(j, "lost", errf("lost", true, "node offline for more than 60 s"))
						return true
					}
				}
				return false
			})
			r := waitRollout(t, c)
			c.mu.Lock()
			defer c.mu.Unlock()
			if r.State != later || !strings.Contains(r.Text, laterWhy) || c.settings.GitHubHoldVersion != hold {
				t.Errorf("held %q; %s: %s", c.settings.GitHubHoldVersion, r.State, r.Text)
			}
		})
	}
}

// A lost connection that comes back is no way out for a version that fails its check.
func TestNodeThatIsBackAfterAFailedCheckCounts(t *testing.T) {
	c := rolloutRig(t)
	c.mu.Lock()
	conn := c.peekLiveLocked("a").conn
	c.liveLocked("a").conn = nil
	c.mu.Unlock()
	time.AfterFunc(50*time.Millisecond, func() { c.mu.Lock(); c.liveLocked("a").conn = conn; c.mu.Unlock() })
	if err := c.checkCanaryExec("a"); err == nil || leftCheck(err) {
		t.Errorf("%v", err)
	}
	// Nor is a model that is only slow, next to a command that failed.
	if !noVerdict(errStillLoading) || !noVerdict(errPoolAway) || noVerdict(errors.New("running a command failed")) {
		t.Error("what counts against a build is mixed up")
	}
}

// A node with running jobs refuses to roll back: the controller waits for them, asks again after a refusal, and does not
// claim a rollback that is not happening.
func TestRollBackOfABusyNode(t *testing.T) {
	sentTo := func(c *Controller) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		u := c.peekLiveLocked("a").update
		return u != nil && u.State == "sent"
	}
	answer := func(c *Controller, state, why string) {
		c.mu.Lock()
		c.liveLocked("a").update = &UpdateStatus{Version: "0.7.3", State: state, Error: why, Updated: time.Now()}
		c.mu.Unlock()
	}
	rig := func(t *testing.T) (*Controller, chan string) {
		c := rolloutRig(t)
		rollbackIdleWait, rollbackAnswerWait = testPatience, testPatience // put back by rolloutRig
		c.jobs["j"] = &JobRec{ID: "j", NodeID: "a", Status: "running"}
		said := make(chan string, 1)
		go func() { said <- c.rollBackCanary("a", "9.9.9") }()
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.restartingLocked("a", time.Now()) }) // no new work meanwhile
		time.Sleep(100 * time.Millisecond)
		if sentTo(c) {
			t.Error("sent to a node that will refuse it")
		}
		c.mu.Lock()
		c.finishJobLocked(c.jobs["j"], "succeeded", nil)
		c.mu.Unlock()
		waitFor(t, func() bool { return sentTo(c) })
		return c, said
	}
	const busy = "jobs are running or an update is in progress"
	t.Run("goes back at the second try", func(t *testing.T) {
		c, said := rig(t)
		answer(c, "failed", busy) // a job came in between
		waitFor(t, func() bool { return sentTo(c) })
		answer(c, "restarting", "")
		if s := <-said; s != "It is being rolled back to v0.7.3." {
			t.Error(s)
		}
	})
	t.Run("stays", func(t *testing.T) {
		c, said := rig(t)
		answer(c, "failed", busy)
		waitFor(t, func() bool { return sentTo(c) })
		answer(c, "failed", busy)
		if s := <-said; !strings.Contains(s, "could not be rolled back to v0.7.3 ("+busy) {
			t.Error(s)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.restartingLocked("a", time.Now()) {
			t.Error("the node stays and gets no work")
		}
	})
}

// When the failed node was the only one, there are no others to speak of.
func TestFailedOnlyNodeNamesNoOthers(t *testing.T) {
	c := rolloutRig(t)
	rolloutCallWait = 20 * time.Second // restored by rolloutRig
	c.nodes["a"].ExecEnabled = true
	answeringNode(t, c, "a", func(JobDispatch) JobResult {
		return JobResult{Status: "failed", Error: &ErrInfo{Code: "x", Message: "broken"}}
	})
	if _, err := c.startRollout([]string{"a"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9"
	c.mu.Unlock()
	if r := waitRollout(t, c); r.State != "failed" || strings.Contains(r.Text, "Not updated: the other") {
		t.Errorf("%s: %s", r.State, r.Text)
	}
}
