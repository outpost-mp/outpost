package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// applyUpdate downloads a release from the controller, verifies and installs
// it under <data>/agent, then restarts into it. Running jobs block an update.
func (n *Node) applyUpdate(u NodeUpdate) {
	status := func(state, errMsg string) {
		_ = n.send("node.update_status", UpdateStatus{Version: u.Version, State: state, Error: errMsg, BytesTotal: u.Bytes})
	}
	if n.local {
		status("failed", "the built-in node updates with the controller")
		return
	}
	if inContainer() {
		status("failed", "this node "+msgImageDecides)
		return
	}
	fail := func(format string, a ...any) {
		msg := withDefenderHint(advised(fmt.Sprintf(format, a...)), n.dataDir)
		log.Printf("update to %s failed: %s", u.Version, msg)
		n.mu.Lock()
		n.updating = false
		n.mu.Unlock()
		status("failed", msg)
	}

	// refuse is fail for a request that is turned down before it has begun: it must leave n.updating as it is. That
	// flag may belong to an update that is downloading or installing right now, and clearing it for a second, refused
	// request let jobs, a rollback or a restart in while the first was still at work.
	refuse := func(format string, a ...any) {
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("update to %s refused: %s", u.Version, msg)
		status("failed", msg)
	}
	if u.Platform != thisPlatform() {
		refuse("the release is for %s and this node is %s: upload the right one, or check for updates again", u.Platform, thisPlatform())
		return
	}
	if compareVersions(u.Version, Version) <= 0 {
		refuse("release %s is not newer than the running %s, so there is nothing to install", u.Version, Version)
		return
	}
	n.mu.Lock()
	if n.updating {
		n.mu.Unlock()
		return
	}
	if running := len(n.jobs); running > 0 {
		n.mu.Unlock()
		refuse("%s still running; try again when the node is idle", countOf(running, "job"))
		return
	}
	n.updating = true
	n.mu.Unlock()

	log.Printf("updating %s -> %s", Version, u.Version)
	status("downloading", "")
	tmp := n.updateDownload(u.SHA256)
	need := 2 * u.Bytes // the download, and the copy that is installed from it
	if st, err := os.Stat(tmp + ".part"); err == nil {
		need -= min(st.Size(), u.Bytes)
	}
	if err := roomForUpdate(n.agentDir(), need); err != nil {
		fail("%v", err)
		return
	}
	err := n.fetchFileWatched(context.Background(), "/v1/releases/"+u.Platform, tmp, u.SHA256, u.Bytes, func(d int64) {
		_ = n.send("node.update_status", UpdateStatus{Version: u.Version, State: "downloading", BytesDone: d, BytesTotal: u.Bytes})
	}, nil, fetchGiveUp)
	if err != nil {
		os.Remove(tmp)
		fail("download: %v", err)
		return
	}
	status("installing", "")
	path, err := installRelease(tmp, n.agentDir(), u.Version, u.SHA256)
	os.Remove(tmp)
	if err != nil {
		fail("%v", err)
		return
	}
	log.Printf("installed %s; restarting into it", path)
	n.stopServers(false) // the new process reloads the model (autoload) and lends again if it was lending
	status("restarting", "")
	time.Sleep(300 * time.Millisecond) // let the status message go out

	n.connMu.Lock()
	if n.conn != nil {
		n.conn.CloseNow()
	}
	n.connMu.Unlock()
	n.replaceProcess(func() { relaunch(n.agentDir(), n.args) })
	n.stays()
	fail("the new version is in place but the restart did not happen: restart Outpost on the node by hand") // only reached if exec failed
}

// updateDownload is where the program with this checksum is downloaded to; whatever other downloads left is removed.
// Named by checksum, because what is left of a cut-off download of one release must not be continued with the
// bytes of the next one.
func (n *Node) updateDownload(sum string) string {
	tmp := filepath.Join(n.agentDir(), ".download-"+sum[:min(12, len(sum))])
	left, _ := filepath.Glob(filepath.Join(n.agentDir(), ".download*"))
	for _, p := range left {
		if p != tmp+".part" {
			os.Remove(p)
		}
	}
	return tmp
}

// stays takes back stopServers when the restart did not happen: models may be loaded again.
func (n *Node) stays() {
	n.leaving.Store(false)
	if n.vllm != nil {
		go func() { // an install that was stopped for the restart: once it has ended
			for i := 0; i < 300 && n.vllm.installing.Load(); i++ {
				time.Sleep(200 * time.Millisecond)
			}
			n.vllm.clearUnfinished()
		}()
	}
}

// applyRollback restarts into an older installed version.
func (n *Node) applyRollback(version string) {
	status := func(state, errMsg string) {
		_ = n.send("node.update_status", UpdateStatus{Version: version, State: state, Error: errMsg})
	}
	if n.local {
		status("failed", "the built-in node rolls back with the controller")
		return
	}
	if inContainer() {
		status("failed", "this node "+msgImageDecides)
		return
	}
	n.mu.Lock()
	busy := len(n.jobs) > 0 || n.updating
	if !busy {
		n.updating = true
	}
	n.mu.Unlock()
	if busy {
		status("failed", "jobs are running or an update is in progress; try again when the node is idle")
		return
	}
	var target agentCopy
	err := probeSave(n.agentDir()) // before the newer versions are moved out of the way
	if err == nil {
		target, err = prepareRollback(n.agentDir(), version)
	}
	if err != nil {
		n.mu.Lock()
		n.updating = false
		n.mu.Unlock()
		status("failed", explainErr(err))
		return
	}
	log.Printf("rolling back %s -> %s", Version, version)
	status("restarting", "")
	time.Sleep(300 * time.Millisecond)
	n.stopServers(false)
	n.connMu.Lock()
	if n.conn != nil {
		n.conn.CloseNow()
	}
	n.connMu.Unlock()
	n.replaceProcess(func() { restartInto(target.path, n.args) })
	n.stays()
	n.mu.Lock()
	n.updating = false
	n.mu.Unlock()
	status("failed", "restart did not happen")
}

// restartSelf stops jobs and the model, then starts this node again in place.
// The model loaded before the restart is loaded again (autoload).
func (n *Node) restartSelf() { n.restartSelfFor("the controller") }

func (n *Node) restartSelfFor(who string) {
	n.mu.Lock()
	if n.updating {
		n.mu.Unlock()
		return
	}
	n.updating, n.restarting = true, true
	running := len(n.jobs)
	n.mu.Unlock()
	log.Printf("restart requested from %s (%d running job(s) will be cancelled)", who, running)
	n.cancelAll()
	if running > 0 {
		time.Sleep(2 * time.Second) // let cancelled jobs report and clean up
	}
	n.stopServers(false)
	n.connMu.Lock()
	if n.conn != nil {
		n.conn.Close(websocket.StatusServiceRestart, "restarting")
	}
	n.connMu.Unlock()
	self, err := os.Executable()
	if err == nil {
		n.replaceProcess(func() { restartInto(self, n.args) })
	}
	log.Printf("could not restart in place (%v); exiting so the service manager starts it again", explainErr(err))
	os.Exit(1)
}

// withDefenderHint explains a Windows antivirus block. Unsigned Go programs
// that download and run new versions of themselves are a common false
// positive for Microsoft Defender; it deletes or locks the file mid-update.
func withDefenderHint(msg, dataDir string) string {
	l := strings.ToLower(msg)
	if !strings.Contains(l, "virus") && !strings.Contains(l, "potentially unwanted") {
		return msg
	}
	return msg + " — Microsoft Defender blocked an Outpost file (a false positive common for unsigned Go programs). " +
		"In an admin PowerShell run: Add-MpPreference -ExclusionPath '" + dataDir + "' then try again."
}

// stopServers stops every server program this node started: the chat model, the embedding, speech and
// reranking servers, the picture server and the one that lends memory. Call it before this process is
// replaced (update, rollback, restart) or exits: the new process knows nothing about the old one's
// children, so one left running keeps its memory and its port until the machine restarts.
// forgetLending also removes the saved lending setup, so the node does not lend again at its next start.
//
// From the first line on nothing new is started (leavingErr): a request that arrives while this process is on its
// way out (a load, a job for the embedding server, a pool that wants this node's memory) would otherwise start a
// program after the stop below has passed, and that program outlives the process with nobody to stop it.
func (n *Node) stopServers(forgetLending bool) {
	n.leaving.Store(true)
	n.mcpEnd()
	n.cancelTune() // a tuning run's benchmark program
	n.bench.stop()
	if n.llama != nil {
		n.llama.stop()
	}
	n.vllm.stopInstall()
	n.vllm.stop()
	n.stopSmallServers()
	if n.sd != nil {
		n.sd.stop()
	}
	if n.rpc != nil {
		n.rpc.stop(forgetLending)
	}
}

// errLeaving is what a request to start a server program hears while this process is being replaced or is ending.
var errLeaving = errors.New("the node is restarting: try again in a minute")

// leavingErr is errLeaving from the moment stopServers begins. Whatever starts a server program asks it twice: before
// it starts the program, and again in the locked step that makes the program known to its manager. stopServers sets
// the flag before it stops that manager, so a program is either known in time to be stopped, or not kept.
func (n *Node) leavingErr() error {
	if n != nil && n.leaving.Load() {
		return errLeaving
	}
	return nil
}
