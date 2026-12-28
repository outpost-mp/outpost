package main

// Holding an update restart of the controller until its transfers finish. A restart cuts off whatever the
// controller is sending or receiving: model downloads into its store (or a network folder), uploads from a
// browser, and files nodes are pulling from it (model copies, update binaries, llama.cpp builds, task inputs).
// It also forgets the model loads that wait on a node's own download or copy. So every update path that
// restarts the controller asks holdForTransfers first:
//   - Update controller and Update everything wait; the Updates bar names what they wait for
//     and offers Restart now and Cancel. There is no timeout: a transfer that stops moving already ends by
//     itself (downloadStallTimeout), so a wait cannot hang on a dead connection.
//   - Automatic install never waits and never forces: it skips, and the next check tries again.
// Downloads into the controller that a restart does cut off (Restart now, a rollback, a service stop) are
// marked in prepareRestart and continue by themselves once the controller is back (ModelRec.ResumeOnStart).
// Rollback is not held: it is the way out of a broken version.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Timings, shortened by tests.
var (
	holdPoll      = time.Second
	resumeDelay   = 5 * time.Second // after start-up, before downloads cut off by a planned restart continue
	uploadIdleFor = 2 * time.Minute // an upload with no chunk for this long has stopped (the page was closed)
	nodeOpFresh   = 5 * time.Minute // a node transfer with no progress report for this long is not counted
)

// restartHold is an update restart that waits for transfers. It is shown in /api/state as restart_hold.
type restartHold struct {
	Version string        `json:"version"`
	Why     string        `json:"why"`   // "update", "update everything"
	State   string        `json:"state"` // waiting | restarting | cancelled | failed
	Text    string        `json:"text"`
	Waiting []string      `json:"waiting"` // what it waits for, one line each
	Started time.Time     `json:"started"`
	Ended   *time.Time    `json:"ended,omitempty"`
	wake    chan struct{} // a press of Restart now or Cancel, so the wait does not sleep out its poll
}

func (h *restartHold) waiting() bool { return h != nil && h.Ended == nil && h.State == "waiting" }

// active is a hold that is waiting or installing: no second controller update may start meanwhile.
func (h *restartHold) active() bool { return h != nil && h.Ended == nil }

// counting wraps a handler that moves a file, so a restart can see that it is running.
func (c *Controller) counting(n *atomic.Int64, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		defer n.Add(-1)
		h(w, r)
	}
}

// nodeTransferOps are the node operations that move files. Their progress reports keep them fresh.
var nodeTransferOps = map[string]string{
	"model.push":  "copying %s to %s",
	"model.fetch": "downloading %s on %s",
	"runtime":     "sending llama.cpp %s to %s",
	"runtime.sd":  "sending %s to %s",
	"toolchain":   "sending %s to %s",
	"model.adopt": "adding %s, found on %s, to the library", // its end is only recorded by the controller that asked
}

// transfersLocked lists the transfers a controller restart would cut off, one readable line each. c.mu must be held.
func (c *Controller) transfersLocked() []string {
	var out []string
	now := time.Now()
	for _, m := range c.models {
		switch {
		case m.Status == "downloading":
			line := m.Name + " downloading to the controller"
			if m.Share != "" {
				line = m.Name + " downloading to a network folder" // not by name: shareName takes another lock
			}
			if m.BytesTotal > 0 {
				line += fmt.Sprintf(" (%d%%)", 100*m.BytesDone/m.BytesTotal)
			}
			out = append(out, line)
		case m.Status == "uploading" && m.Source == "upload" && (m.uploading || now.Sub(m.lastChunk) < uploadIdleFor):
			out = append(out, m.Name+" uploading from a browser")
		}
	}
	for _, j := range c.jobs {
		if j.Files == jobFilesComing {
			out = append(out, "files of a command being copied from "+j.NodeName)
		}
	}
	for id, lv := range c.lives {
		u := lv.update
		if u == nil {
			continue
		}
		if c.peekLiveLocked(id).conn != nil && now.Sub(u.Updated) < 10*time.Minute && (u.State == "sent" || u.State == "downloading" || u.State == "installing") {
			out = append(out, c.nodeLabelLocked(id)+" downloading its update")
		}
	}
	for id, lv := range c.lives {
		op := lv.op
		if op == nil {
			continue
		}
		format, ok := nodeTransferOps[op.Op]
		if !ok || c.peekLiveLocked(id).conn == nil || now.Sub(op.Updated) > nodeOpFresh || (op.State != "downloading" && op.State != "preparing" && (op.Op != "model.adopt" || op.State != "checking")) {
			continue
		}
		out = append(out, fmt.Sprintf(format, op.Target, c.nodeLabelLocked(id)))
	}
	for _, h := range c.sealed { // Hermes or OpenClaw: a large download, then everyone's copy is restarted
		if line := h.underWay(); line != "" {
			out = append(out, line)
		}
	}
	sort.Strings(out)
	if n := c.serving.Load(); n > 0 && len(out) == 0 {
		// A file is streaming to a node that the lines above do not name (a task's inputs, a node fetching by itself).
		out = append(out, fmt.Sprintf("%d file%s being sent to nodes", n, map[bool]string{true: "", false: "s"}[n == 1]))
	}
	if n := c.relUploads.Load(); n > 0 {
		out = append(out, "a release upload")
	}
	return out
}

// restartSoon: work that starts by itself and would be cut off waits until the controller is back.
func (c *Controller) restartSoon() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restartHold.active()
}

func (c *Controller) transfers() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.transfersLocked()
}

// errHoldCancelled is returned by holdForTransfers when the owner pressed Cancel.
var errHoldCancelled = errors.New("the controller restart was cancelled; it still runs v" + Version)

// holdForTransfers waits until no transfer runs (and, with waitTasks, no task works), or the owner presses
// Restart now (it returns the hold and nil for both), or Cancel (errHoldCancelled). It returns at once when
// nothing is moving. onWait, when set, is told what it waits for on each poll (Update everything shows it on
// its own line). Afterwards the hold stays in /api/state with State "restarting"; endHold records the end.
func (c *Controller) holdForTransfers(why, version string, waitTasks bool, onWait func(text string)) (*restartHold, error) {
	c.mu.Lock()
	if c.restartHold.active() {
		c.mu.Unlock()
		return nil, errors.New("the controller is already waiting to restart")
	}
	h := &restartHold{Version: version, Why: why, State: "waiting", Started: time.Now(), wake: make(chan struct{}, 1)}
	c.restartHold = h
	c.mu.Unlock()
	logged := false
	for {
		// Checked first, outside c.mu (it takes each task's lock): a task started while transfers ran
		// would be cut off as well. Update controller alone does not wait for tasks (they resume).
		tasks := waitTasks && c.tasksBusy()
		c.mu.Lock()
		// A press (handleRestartHold) changes State under c.mu, so it is seen here before anything else.
		switch h.State {
		case "cancelled":
			c.mu.Unlock()
			c.endHold(h, "cancelled", "Cancelled: the controller was not restarted and still runs v"+Version+".")
			log.Printf("%s: controller restart cancelled", why)
			return h, errHoldCancelled
		case "restarting":
			cut := strings.Join(h.Waiting, "; ")
			h.Text, h.Waiting = "Restarting the controller on v"+version+" now, as asked", nil
			c.mu.Unlock()
			log.Printf("%s: Restart now pressed; cutting off: %s", why, cut)
			return h, nil
		}
		list := c.transfersLocked()
		if tasks {
			list = append(list, "running tasks")
		}
		if len(list) == 0 {
			h.State, h.Waiting, h.Text = "restarting", nil, "Restarting the controller on v"+version
			c.mu.Unlock()
			if logged {
				log.Printf("%s: transfers finished; restarting the controller", why)
			}
			return h, nil
		}
		h.Waiting = list
		h.Text = fmt.Sprintf("Waiting for %d transfer%s to finish before restarting the controller", len(list), map[bool]string{true: "", false: "s"}[len(list) == 1])
		if tasks && len(list) == 1 {
			h.Text = "Waiting for running tasks to finish before restarting the controller"
		}
		text := h.Text
		c.mu.Unlock()
		if !logged {
			log.Printf("%s: controller restart for v%s waits for: %s", why, version, strings.Join(list, "; "))
			logged = true
		}
		if onWait != nil {
			onWait(text + ".")
		}
		select {
		case <-h.wake:
		case <-time.After(holdPoll):
		}
	}
}

// endHold records how a hold ended (failed, cancelled), so the Updates bar can say so.
func (c *Controller) endHold(h *restartHold, state, text string) {
	if h == nil {
		return
	}
	now := time.Now()
	c.mu.Lock()
	h.State, h.Text, h.Ended, h.Waiting = state, text, &now, nil
	c.mu.Unlock()
}

// handleRestartHold is Restart now ({"action":"now"}) and Cancel ({"action":"cancel"}) on a waiting restart.
func (c *Controller) handleRestartHold(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || (req.Action != "now" && req.Action != "cancel") {
		writeJSON(w, 400, map[string]string{"error": `action must be "now" or "cancel"`})
		return
	}
	c.mu.Lock()
	h := c.restartHold
	if !h.waiting() {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "the controller is not waiting to restart"})
		return
	}
	h.State = map[string]string{"now": "restarting", "cancel": "cancelled"}[req.Action] // a second press finds it not waiting
	version := h.Version
	c.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
	writeJSON(w, 200, map[string]string{"version": version, "action": req.Action})
}

// markDownloadsForResume is called by prepareRestart: downloads into the controller that the restart cuts off
// continue by themselves when it is back (loadModels).
func (c *Controller) markDownloadsForResume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.models {
		if m.Status == "downloading" && m.Storage != "direct" && !m.ResumeOnStart {
			m.ResumeOnStart = true
			c.saveModelLocked(m)
		}
	}
}

// clearResumeMarks undoes markDownloadsForResume when the restart did not happen, so a later crash still
// leaves them waiting for Resume.
func (c *Controller) clearResumeMarks() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.models {
		if m.ResumeOnStart {
			m.ResumeOnStart = false
			c.saveModelLocked(m)
		}
	}
}

// resumeAfterRestart continues a download that a planned restart cut off, once start-up is done. In safe mode
// (a crash loop, safemode.go) nothing starts by itself: it waits for Resume.
func (c *Controller) resumeAfterRestart(m *ModelRec) {
	time.Sleep(resumeDelay)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models[m.Name] != m || m.Status != "paused" {
		return // removed, or already resumed by hand
	}
	if c.safeMode {
		m.Error = "stopped by a controller restart; click Resume to continue"
		return
	}
	log.Printf("model %s: continuing the download a controller restart cut off", m.Name)
	c.startModelWorkLocked(m)
}
