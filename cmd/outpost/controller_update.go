package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const maxUploadBytes = 512 << 20

type Release struct {
	Platform string    `json:"platform"`
	Version  string    `json:"version"`
	SHA256   string    `json:"sha256"`
	Bytes    int64     `json:"bytes"`
	Uploaded time.Time `json:"uploaded"`
	FileName string    `json:"file_name"`
}

func (c *Controller) releasesDir() string { return filepath.Join(c.dataDir, "releases") }
func (c *Controller) agentDir() string    { return filepath.Join(c.dataDir, "agent") }

func (c *Controller) releasePath(platform string) string {
	goos, _, _ := strings.Cut(platform, "-")
	return filepath.Join(c.releasesDir(), platform, "outpost"+exeSuffix(goos))
}

// releaseTempName reports whether name is one of the temporary files written into releases/ while a binary is
// uploaded (.upload-*) or fetched from GitHub (.github-*).
func releaseTempName(name string) bool {
	return strings.HasPrefix(name, ".upload-") || strings.HasPrefix(name, ".github-")
}

func (c *Controller) loadReleases() {
	c.releases = map[string]*Release{}
	entries, _ := os.ReadDir(c.releasesDir())
	for _, e := range entries {
		if releaseTempName(e.Name()) && !e.IsDir() {
			// An upload or a download from GitHub that a crash or power cut interrupted: nothing uses it at start,
			// and each can be as large as a binary, so a few would fill the disk.
			if os.Remove(filepath.Join(c.releasesDir(), e.Name())) == nil {
				log.Printf("releases: removed the leftover temporary file %s", e.Name())
			}
			continue
		}
		b, err := os.ReadFile(filepath.Join(c.releasesDir(), e.Name(), "release.json"))
		if err != nil {
			continue
		}
		var r Release
		if json.Unmarshal(b, &r) == nil && r.Platform == e.Name() {
			c.releases[r.Platform] = &r
		}
	}
	c.pruneAddNodeCopies()
}

// handleUploadRelease accepts one binary as the raw request body (X-Filename header).
func (c *Controller) handleUploadRelease(w http.ResponseWriter, r *http.Request) {
	if err := os.MkdirAll(c.releasesDir(), 0o700); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	tmp, err := os.CreateTemp(c.releasesDir(), ".upload-*")
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxUploadBytes))
	tmp.Close()
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "upload failed: " + err.Error()})
		return
	}
	rel, err := c.installRelease(tmp.Name(), filepath.Base(r.Header.Get("X-Filename")))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, rel)
}

// installRelease moves the binary at src (which must be on the releases
// volume) into place as the release for its own platform.
func (c *Controller) installRelease(src, fileName string) (*Release, error) {
	platform, version, err := inspectBinary(src)
	if err != nil {
		return nil, err
	}
	sum, size, err := fileSHA256(src)
	if err != nil {
		return nil, err
	}
	dst := c.releasePath(platform)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return nil, err
	}
	if err := os.Rename(src, dst); err != nil {
		return nil, err
	}
	_ = os.Chmod(dst, 0o755)
	rel := &Release{Platform: platform, Version: version, SHA256: sum, Bytes: size, Uploaded: time.Now(), FileName: fileName}
	b, _ := json.MarshalIndent(rel, "", "  ")
	_ = writeFileAtomic(filepath.Join(filepath.Dir(dst), "release.json"), b, 0o600)
	c.mu.Lock()
	c.releases[platform] = rel
	c.mu.Unlock()
	log.Printf("release uploaded: %s %s (%d bytes)", platform, version, size)
	return rel, nil
}

func (c *Controller) handleDeleteRelease(w http.ResponseWriter, r *http.Request) {
	p := r.PathValue("platform")
	c.mu.Lock()
	_, ok := c.releases[p]
	delete(c.releases, p)
	c.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "no such release"})
		return
	}
	_ = os.RemoveAll(filepath.Dir(c.releasePath(p)))
	_ = os.RemoveAll(c.addNodeDir(p))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleServeRelease lets an authenticated node download a release binary.
func (c *Controller) handleServeRelease(w http.ResponseWriter, r *http.Request) {
	if c.nodeFromBearer(r) == nil {
		writeJSON(w, 401, ErrInfo{Code: "bad_key", Message: "unknown node key"})
		return
	}
	p := r.PathValue("platform")
	c.mu.Lock()
	_, ok := c.releases[p]
	c.mu.Unlock()
	if !ok {
		writeJSON(w, 404, ErrInfo{Code: "no_release", Message: "no release uploaded for " + p})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, c.releasePath(p))
}

// updateCandidateLocked returns the release a node could update to, if newer.
func (c *Controller) updateCandidateLocked(n *NodeRec) *Release {
	if n.Hello == nil || n.Local { // the built-in node runs the controller's own binary
		return nil
	}
	rel := c.releases[platformKey(n.Hello.OS, n.Hello.Arch)]
	if rel == nil || compareVersions(rel.Version, n.Hello.AgentVersion) <= 0 {
		return nil
	}
	return rel
}

func (c *Controller) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := c.startNodeUpdate(id); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) startNodeUpdate(id string) error {
	c.mu.Lock()
	n, ok := c.nodes[id]
	nc := c.conns[id]
	if !ok || nc == nil {
		c.mu.Unlock()
		return errors.New("node is offline")
	}
	rel := c.updateCandidateLocked(n)
	if rel == nil {
		c.mu.Unlock()
		return errors.New("no newer release uploaded for this node's platform")
	}
	if c.runningLocked(id) > 0 {
		c.mu.Unlock()
		return errors.New("node has running jobs; try again when it is idle")
	}
	if probs := updatePreflight(n.Hello, rel); len(probs) > 0 {
		c.mu.Unlock()
		return errors.New("not updating: " + strings.Join(probs, "; "))
	}
	c.updates[id] = &UpdateStatus{Version: rel.Version, State: "sent", BytesTotal: rel.Bytes, Updated: time.Now()}
	c.recordNodeEvent(id, "update", "Update to "+rel.Version+" sent", "")
	msg := NodeUpdate{Version: rel.Version, Platform: rel.Platform, SHA256: rel.SHA256, Bytes: rel.Bytes}
	c.mu.Unlock()
	log.Printf("node %s: update to %s requested", id, rel.Version)
	return nc.send("node.update", msg)
}

func (c *Controller) handleUpdateAll(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	var ids []string
	for id, n := range c.nodes {
		if c.conns[id] != nil && c.updateCandidateLocked(n) != nil {
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	sort.Strings(ids)
	// One node first; the rest follow once it passes a quick check (rollout.go).
	canary, err := c.startRollout(ids)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"started": 1, "canary": c.nodeLabel(canary), "waiting": len(ids) - 1})
}

// handleUpdateSelected is "Update" on ticked nodes: POST /api/nodes/update {"ids":["a","b"]}.
// It goes through the same canary rollout as Update all (one node per platform first, the rest only
// after it passes, rolled back if it fails), so ticking nodes never skips that guard. Nodes that are
// offline, built in, or already current are left out and named in "skipped".
func (c *Controller) handleUpdateSelected(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || len(req.IDs) == 0 || len(req.IDs) > 1000 {
		writeJSON(w, 400, map[string]string{"error": "pick at least one node"})
		return
	}
	type skip struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}
	var ids []string
	var skipped []skip
	seen := map[string]bool{}
	c.mu.Lock()
	for _, id := range req.IDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		n := c.nodes[id]
		switch {
		case n == nil:
			skipped = append(skipped, skip{id, "no such node"})
		case c.conns[id] == nil:
			skipped = append(skipped, skip{id, "offline"})
		case c.updateCandidateLocked(n) == nil:
			skipped = append(skipped, skip{id, "already up to date or no release for it"})
		default:
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	sort.Strings(ids)
	canary, err := c.startRollout(ids)
	if err != nil {
		writeJSON(w, 409, map[string]any{"error": err.Error(), "skipped": skipped})
		return
	}
	writeJSON(w, 200, map[string]any{"started": 1, "canary": c.nodeLabel(canary), "waiting": len(ids) - 1, "skipped": skipped})
}

// handleUpdateController installs the release for the controller's own platform and restarts into it.
// The web UI is embedded, so it updates too. The restart first waits for transfers (restart_hold.go):
// the answer says what it waits for, and the Updates bar shows it with Restart now and Cancel.
func (c *Controller) handleUpdateController(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	rel := c.controllerReleaseLocked()
	busy := c.restartHold.active() || c.everything.running()
	waiting := c.transfersLocked()
	c.mu.Unlock()
	if rel == nil {
		writeJSON(w, 409, map[string]string{"error": "no newer release uploaded for " + thisPlatform()})
		return
	}
	if busy {
		writeJSON(w, 409, map[string]string{"error": "an update of the controller is already running; see the Updates page"})
		return
	}
	log.Printf("controller update to %s requested", rel.Version)
	writeJSON(w, 200, map[string]any{"version": rel.Version, "waiting": waiting})
	go func() {
		time.Sleep(500 * time.Millisecond) // let the answer reach the page
		c.updateControllerHeld(rel, "update", false)
	}()
}

// updateControllerHeld waits for transfers, then installs rel and restarts into it. A failure or a Cancel is
// kept in the hold, where the Updates bar shows it. It only returns when the restart did not happen.
func (c *Controller) updateControllerHeld(rel *Release, why string, waitTasks bool) error {
	h, err := c.holdForTransfers(why, rel.Version, waitTasks, nil)
	if err != nil {
		return err
	}
	// The wait may have been long: install the release that is there now (a check may have replaced it).
	c.mu.Lock()
	rel = c.controllerReleaseLocked()
	c.mu.Unlock()
	if rel == nil {
		c.endHold(h, "done", "The controller already runs the newest release.")
		return nil
	}
	if err := c.restartIntoRelease(rel, why); err != nil {
		c.endHold(h, "failed", "The controller update failed: "+err.Error())
		return err
	}
	c.endHold(h, "done", "Restarted") // only reached when a test replaces the restart
	return nil
}

// ---- sessions survive controller restarts (and updates) ----

func (c *Controller) sessionsPath() string { return filepath.Join(c.dataDir, "sessions.json") }

func (c *Controller) loadSessions() {
	b, err := os.ReadFile(c.sessionsPath())
	if err != nil {
		return
	}
	var m map[string]time.Time
	if json.Unmarshal(b, &m) == nil {
		for k, v := range m {
			if time.Now().Before(v) {
				c.sessions[k] = v
			}
		}
	}
	if mb, err := os.ReadFile(c.sessionsPath() + ".meta"); err == nil {
		var meta map[string]sessionMeta
		if json.Unmarshal(mb, &meta) == nil {
			for k, v := range meta {
				if _, ok := c.sessions[k]; ok {
					c.sessMeta[k] = v
				}
			}
		}
	}
}

// saveSessionsLocked must be called with c.mu held.
func (c *Controller) saveSessionsLocked() {
	b, _ := json.Marshal(c.sessions)
	c.files.write(c.sessionsPath(), b, 0o600, false) // asyncwrite.go
	mb, _ := json.Marshal(c.sessMeta)
	c.files.write(c.sessionsPath()+".meta", mb, 0o600, false)
}

func (c *Controller) handleRollbackNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	n := c.nodes[id]
	nc := c.conns[id]
	var to string
	if n != nil && n.Hello != nil {
		to = n.Hello.RollbackTo
	}
	running := c.runningLocked(id)
	if to != "" && nc != nil && running == 0 {
		c.holdAfterRollbackLocked(n.Hello.AgentVersion)
		c.updates[id] = &UpdateStatus{Version: to, State: "sent", Updated: time.Now()}
		c.recordNodeEvent(id, "rollback", "Rollback to "+to+" sent", "")
	}
	c.mu.Unlock()
	switch {
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": "node is offline"})
	case to == "":
		writeJSON(w, 409, map[string]string{"error": "this node has no older version to roll back to"})
	case running > 0:
		writeJSON(w, 409, map[string]string{"error": "node has running jobs; try again when it is idle"})
	default:
		log.Printf("node %s: rollback to %s requested", id, to)
		if err := nc.send("node.rollback", NodeRollback{Version: to}); err != nil {
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"version": to})
	}
}

func (c *Controller) handleRollbackController(w http.ResponseWriter, r *http.Request) {
	to := previousVersion(c.agentDir())
	if to == "" {
		writeJSON(w, 409, map[string]string{"error": "no older controller version is installed"})
		return
	}
	target, err := prepareRollback(c.agentDir(), to)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.mu.Lock()
	c.holdAfterRollbackLocked(Version)
	c.mu.Unlock()
	log.Printf("controller rollback to %s; restarting", to)
	writeJSON(w, 200, map[string]string{"version": to})
	go func() {
		time.Sleep(500 * time.Millisecond)
		c.prepareRestart("rollback")
		restartInto(target.path, os.Args[1:])
		controllerClosing.Store(false)
		c.clearResumeMarks()
		log.Printf("controller rollback restart failed; still running %s", Version)
	}()
}

func (c *Controller) handleRestartNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	nc := c.conns[id]
	if nc != nil {
		c.restarts[id] = time.Now()
	}
	c.mu.Unlock()
	if nc == nil {
		writeJSON(w, 409, map[string]string{"error": "node is offline"})
		return
	}
	log.Printf("node %s: restart requested", id)
	if err := nc.send("node.restart", struct{}{}); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	c.recordNodeEvent(id, "restart", "Restart asked from the web UI", "")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// nodeHas reports whether a node said it understands a newer message.
func (c *Controller) nodeHasLocked(id, feature string) bool {
	n := c.nodes[id]
	if n == nil || n.Hello == nil {
		return false
	}
	for _, f := range n.Hello.Features {
		if f == feature {
			return true
		}
	}
	return false
}

// handlePauseNode is the Pause menu on a node card. POST /api/nodes/{id}/pause
// {"mode":"drain|now|resume","minutes":60}
func (c *Controller) handlePauseNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req NodePause
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	if req.Mode != "drain" && req.Mode != "now" && req.Mode != "resume" {
		writeJSON(w, 400, map[string]string{"error": "mode must be drain, now or resume"})
		return
	}
	if req.Minutes < 0 || req.Minutes > 7*24*60 {
		writeJSON(w, 400, map[string]string{"error": "minutes must be between 0 and a week"})
		return
	}
	c.mu.Lock()
	nc := c.conns[id]
	has := c.nodeHasLocked(id, "node.pause")
	c.mu.Unlock()
	switch {
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": "node is offline"})
		return
	case !has:
		writeJSON(w, 409, map[string]string{"error": "this node runs an older Outpost that can only be paused from its tray icon; update it first"})
		return
	}
	log.Printf("node %s: pause %s (%d min) from the web UI", id, req.Mode, req.Minutes)
	if err := nc.send("node.pause", req); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	if req.Mode == "resume" {
		c.recordNodeEvent(id, "resume", "Resumed", "")
	} else {
		c.recordNodeEvent(id, "pause", "Paused ("+req.Mode+")", "")
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
