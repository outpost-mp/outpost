package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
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
			if st, err := os.Stat(c.releasePath(r.Platform)); err != nil || (r.Bytes != 0 && st.Size() != r.Bytes) {
				// The file was replaced and its record was not (a crash or a full disk between the two): its version
				// and checksum are not this file's, so every update with it would fail. The next check fetches it again.
				log.Printf("releases: the stored program for %s does not match its record and is not used", r.Platform)
				continue
			}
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
	if err := roomForUpdate(c.releasesDir(), r.ContentLength); err != nil {
		writeJSON(w, 507, map[string]string{"error": "the controller: " + err.Error()})
		return
	}
	tmp, err := os.CreateTemp(c.releasesDir(), ".upload-*")
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, http.MaxBytesReader(w, untilQuiet(w, r.Body), maxUploadBytes))
	tmp.Close()
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "the upload failed: " + err.Error()})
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
	return c.installReleaseIf(src, fileName, nil)
}

// installReleaseIf is installRelease that asks still, under c.mu, right before the file takes its place; an error from
// it leaves the stored release as it was. Everything before that can take seconds on a busy disk.
func (c *Controller) installReleaseIf(src, fileName string, still func() error) (*Release, error) {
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
	c.keepAddNodeCopy(platform, version)
	_ = os.Chmod(src, 0o755)
	if err := syncFile(src); err != nil { // before c.mu is taken: it can take a while
		return nil, err
	}
	rel := &Release{Platform: platform, Version: version, SHA256: sum, Bytes: size, Uploaded: time.Now(), FileName: fileName}
	c.mu.Lock() // file and record change together: Add node decides by the record and then serves the file
	if still != nil {
		err = still()
	}
	if err == nil {
		err = os.Rename(src, dst)
	}
	if err == nil {
		c.releases[platform] = rel
	}
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	b, _ := json.MarshalIndent(rel, "", "  ")
	if err := writeFileAtomic(filepath.Join(filepath.Dir(dst), "release.json"), b, 0o600); err != nil {
		c.mu.Lock()
		delete(c.releases, platform) // as a restart would: the file and the record on disk no longer match
		c.mu.Unlock()
		return nil, err
	}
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
		writeJSON(w, 404, map[string]string{"error": gone("release")})
		return
	}
	_ = os.RemoveAll(filepath.Dir(c.releasePath(p)))
	syncDir(c.releasesDir()) // or a power cut brings it back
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
	if n.Hello != nil && n.Hello.Container { // its image decides (container.go)
		return nil
	}
	return c.newerReleaseLocked(n)
}

// newerReleaseLocked is updateCandidateLocked for nodes in a container too, to tell the person that there is a newer image.
func (c *Controller) newerReleaseLocked(n *NodeRec) *Release {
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

var errNodeBusy = errors.New("the node has running jobs, or files of one are being copied from it: try again when it is idle, or pause it first so that no new ones start")

func (c *Controller) startNodeUpdate(id string) error { return c.startNodeUpdateTo(id, "") }

// startNodeUpdateTo sends the node the newest release for its system. With a sum it refuses any other build: a
// rollout tested that one on its first node, and a newer upload since then has been tested nowhere.
func (c *Controller) startNodeUpdateTo(id, sum string) error {
	c.mu.Lock()
	n, ok := c.nodes[id]
	nc := c.peekLiveLocked(id).conn
	if !ok || nc == nil {
		c.mu.Unlock()
		return errors.New(msgNodeOffline)
	}
	if n.Hello != nil && n.Hello.Container {
		c.mu.Unlock()
		return errors.New("this node " + msgImageDecides)
	}
	rel := c.updateCandidateLocked(n)
	if rel == nil {
		c.mu.Unlock()
		return errors.New("no newer release is uploaded for this node's system: check for updates or upload one on the Nodes page (Details in the update bar)")
	}
	if sum != "" && rel.SHA256 != sum {
		c.mu.Unlock()
		return fmt.Errorf("%w: v%s", errReplaced, rel.Version)
	}
	if c.runningLocked(id) > 0 || c.jobFilesComingLocked(id) {
		c.mu.Unlock()
		return errNodeBusy
	}
	if probs := updatePreflight(n.Hello, rel); len(probs) > 0 {
		c.mu.Unlock()
		return errors.New("not updating: " + strings.Join(probs, "; "))
	}
	before, sent := c.peekLiveLocked(id).update, &UpdateStatus{Version: rel.Version, State: "sent", BytesTotal: rel.Bytes, Updated: time.Now()}
	c.liveLocked(id).update = sent
	c.recordNodeEvent(id, "update", "Update to "+rel.Version+" sent", "")
	msg := NodeUpdate{Version: rel.Version, Platform: rel.Platform, SHA256: rel.SHA256, Bytes: rel.Bytes}
	c.mu.Unlock()
	log.Printf("node %s: update to %s requested", id, rel.Version)
	err := nc.send("node.update", msg)
	if err != nil {
		c.updateNotSent(id, sent, before)
	}
	return err
}

// updateNotSent takes back the "requested" of an update or rollback that never left: it kept the node's buttons away
// for ten minutes.
func (c *Controller) updateNotSent(id string, sent, before *UpdateStatus) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if live := c.peekLiveLocked(id); live.update == sent {
		live.update = before
	}
}

// handleUpdateSelected is "Update" on ticked nodes: POST /api/nodes/update {"ids":["a","b"]}.
// It goes through the canary rollout (one node per platform first, the rest in waves
// after it passes, rolled back if one fails), so ticking nodes never skips that guard. Nodes that are
// offline, built in, or already current are left out and named in "skipped".
func (c *Controller) handleUpdateSelected(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil || len(req.IDs) == 0 {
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
		case c.peekLiveLocked(id).conn == nil:
			skipped = append(skipped, skip{id, "offline"})
		case n.Hello != nil && n.Hello.Container:
			skipped = append(skipped, skip{id, msgImageDecides})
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
	if inContainer() {
		writeJSON(w, 409, map[string]string{"error": "this controller " + msgImageDecides})
		return
	}
	c.mu.Lock()
	rel := c.controllerReleaseLocked()
	busy := c.restartHold.active() || c.everything.running()
	rolling := c.rollout.running()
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
	if rolling { // the rollout is only in memory: a restart would leave the other nodes, and the check of the first ones
		writeJSON(w, 409, map[string]string{"error": errNodesUpdating.Error()})
		return
	}
	log.Printf("controller update to %s requested", rel.Version)
	writeJSON(w, 200, map[string]any{"version": rel.Version, "waiting": waiting})
	go func() {
		time.Sleep(500 * time.Millisecond) // let the answer reach the page
		c.updateControllerHeld(rel, "update")
	}()
}

var errNodesUpdating = errors.New("nodes are being updated and checked: update the controller when that has ended")

// updateControllerHeld waits for transfers, then installs rel and restarts into it. A failure or a Cancel is
// kept in the hold, where the Updates bar shows it. It only returns when the restart did not happen.
func (c *Controller) updateControllerHeld(rel *Release, why string) error {
	h, err := c.holdForTransfers(why, rel.Version, false, nil)
	if err != nil {
		return err
	}
	// The wait may have been long: install the release that is there now (a check may have replaced it).
	c.mu.Lock()
	rel = c.controllerReleaseLocked()
	rolling := c.rollout.running() // or an update of nodes may have begun
	c.mu.Unlock()
	if rel == nil {
		c.endHold(h, "done", "The controller already runs the newest release.")
		return nil
	}
	if rolling {
		c.endHold(h, "failed", "The controller was not restarted: "+errNodesUpdating.Error()+".")
		return errNodesUpdating
	}
	if err := c.restartIntoRelease(rel, why); err != nil {
		log.Printf("the controller update to %s failed: %v", rel.Version, explainErr(err))
		c.endHold(h, "failed", "The controller update failed: "+err.Error())
		return err
	}
	c.endHold(h, "done", "Restarted") // only reached when a test replaces the restart
	return nil
}

func (c *Controller) handleRollbackNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	n := c.nodes[id]
	nc := c.peekLiveLocked(id).conn
	var to, left string
	if n != nil && n.Hello != nil {
		to, left = n.Hello.RollbackTo, n.Hello.AgentVersion
	}
	running := c.runningLocked(id)
	if c.jobFilesComingLocked(id) {
		running++
	}
	boxed := n != nil && n.Hello != nil && n.Hello.Container
	var hold rollbackHold
	before, sent := c.peekLiveLocked(id).update, &UpdateStatus{Version: to, State: "sent", Updated: time.Now()}
	if to != "" && nc != nil && running == 0 {
		hold = c.holdForRollbackLocked(left)
		c.liveLocked(id).update = sent
		c.recordNodeEvent(id, "rollback", "Rollback to "+to+" sent", "")
	}
	c.mu.Unlock()
	switch {
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
	case boxed:
		writeJSON(w, 409, map[string]string{"error": "this node " + msgImageDecides})
	case to == "":
		writeJSON(w, 409, map[string]string{"error": "this node has no older version to roll back to"})
	case running > 0:
		writeJSON(w, 409, map[string]string{"error": errNodeBusy.Error()})
	default:
		c.settingsSavedNow() // that this version is held back, or it could be sent again after a crash
		log.Printf("node %s: rollback to %s requested", id, to)
		if err := nc.send("node.rollback", NodeRollback{Version: to}); err != nil {
			c.updateNotSent(id, sent, before)
			c.unholdRollback(hold)
			writeJSON(w, 502, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"version": to})
	}
}

// rollbackHold is what a rollback changed about holding its version back, so that it can be taken back.
type rollbackHold struct {
	from, held, wentBack string        // the version left, and what stood in the two places before
	rollout              *rolloutState // the rollout that wentBack belongs to
	no                   int           // c.holdNo after it
}

// holdForRollbackLocked is holdAfterRollbackLocked for a rollback that may still fail to be sent. c.mu must be held.
func (c *Controller) holdForRollbackLocked(from string) rollbackHold {
	h := rollbackHold{from: from, held: c.settings.GitHubHoldVersion, rollout: c.rollout}
	if c.rollout != nil {
		h.wentBack = c.rollout.wentBack
	}
	c.holdAfterRollbackLocked(from)
	h.no = c.holdNo
	return h
}

// unholdRollback takes the hold of a rollback back that was not sent: the node still runs that version. When another
// node left a version meanwhile, or somebody changed the hold, it stays.
func (c *Controller) unholdRollback(h rollbackHold) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.holdNo != h.no {
		return
	}
	if h.rollout != nil && c.rollout == h.rollout && h.rollout.wentBack == h.from {
		h.rollout.wentBack = h.wentBack
	}
	if c.settings.GitHubHoldVersion == h.from && h.held != h.from {
		c.settings.GitHubHoldVersion = h.held
		c.saveSettingsKeptLocked()
	}
}

func (c *Controller) handleRollbackController(w http.ResponseWriter, r *http.Request) {
	if inContainer() {
		writeJSON(w, 409, map[string]string{"error": "this controller " + msgImageDecides})
		return
	}
	to := previousVersion(c.agentDir())
	if to == "" {
		writeJSON(w, 409, map[string]string{"error": "no older controller version is kept on this machine, so there is nothing to go back to"})
		return
	}
	if err := c.canSave("which version to start"); err != nil { // before the newer versions are moved out of the way
		writeJSON(w, 507, map[string]string{"error": err.Error()})
		return
	}
	if err := c.restoreAllTrees(r.Context()); err != nil { // projects_trees_tidy.go
		writeJSON(w, 500, map[string]string{"error": "the controller was not rolled back: " + err.Error()})
		return
	}
	target, err := prepareRollback(c.agentDir(), to)
	if err != nil {
		noTreeTidy.Store(false)
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.mu.Lock()
	c.holdAfterRollbackLocked(Version)
	c.mu.Unlock()
	c.settingsSavedNow() // or the version just left is installed again
	log.Printf("controller rollback to %s; restarting", to)
	writeJSON(w, 200, map[string]string{"version": to})
	go func() {
		time.Sleep(500 * time.Millisecond)
		c.prepareSwitch("rollback")
		c.dropChatCopies(to)
		restartInto(target.path, os.Args[1:])
		noChatCopies.Store(false)
		noTreeTidy.Store(false)
		c.restartFailed()
		log.Printf("controller rollback restart failed; still running %s", Version)
	}()
}

// chatCopiesSince is the first version that keeps, and deletes, a second copy of each chat.
const chatCopiesSince = "1.5.16"

// noChatCopies: chats are saved without a second copy, from dropChatCopies until this process is replaced.
var noChatCopies atomic.Bool

// dropChatCopies deletes the second copies of the chats before a rollback to a version that does not know them. That
// version would delete a chat and leave its copy: the text stays on the disk, and the next newer version reports a missing
// chat (lab2, 2026-12-25). A copy whose chat is missing or damaged is left alone. The copies come back as chats are saved.
func (c *Controller) dropChatCopies(to string) {
	if compareVersions(to, chatCopiesSince) >= 0 {
		return
	}
	noChatCopies.Store(true) // answers go on until the process is replaced, and each save would bring a copy back
	copies, _ := filepath.Glob(filepath.Join(c.chatsDir(), "*.json.bak"))
	n := 0
	for _, p := range copies {
		if c.dropChatCopy(p) {
			n++
		}
	}
	if n > 0 {
		log.Printf("rollback: deleted the second copies of %s, which %s would leave behind when a chat is deleted", countOf(n, "chat"), to)
	}
}

func (c *Controller) dropChatCopy(p string) bool {
	main := strings.TrimSuffix(p, ".bak")
	if ch := c.getChat(strings.TrimSuffix(filepath.Base(main), ".json")); ch != nil {
		ch.mu.Lock() // a save that has begun still writes the copy: let it finish first
		defer ch.mu.Unlock()
	}
	if b, err := os.ReadFile(main); err != nil || !json.Valid(b) {
		return false
	}
	if err := os.Remove(p); err != nil {
		log.Printf("rollback: %s could not be deleted: %v", c.relPath(p), explainErr(err))
		return false
	}
	return true
}

func (c *Controller) handleRestartNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	nc := c.peekLiveLocked(id).conn
	if nc != nil {
		c.liveLocked(id).restarts = time.Now()
	}
	c.mu.Unlock()
	if nc == nil {
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	}
	log.Printf("node %s: restart requested", id)
	if err := nc.send("node.restart", struct{}{}); err != nil {
		c.mu.Lock()
		c.peekLiveLocked(id).restarts = time.Time{} // no restart is coming: chats must not wait for one (restartingLocked)
		c.mu.Unlock()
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
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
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
	nc := c.peekLiveLocked(id).conn
	has := c.nodeHasLocked(id, "node.pause")
	c.mu.Unlock()
	switch {
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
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
