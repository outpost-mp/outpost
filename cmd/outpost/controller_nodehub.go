package main

// Node API: join, WebSocket hub, message handling, offline sweeper. Split out of controller.go.

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
)

// ---- node API ----

func (c *Controller) handleJoin(w http.ResponseWriter, r *http.Request) {
	var req JoinRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, 400, ErrInfo{Code: "bad_request", Message: "bad json"})
		return
	}
	req.Hostname = cleanHostname(req.Hostname)
	c.mu.Lock()
	code, ok := c.joinCodes[req.Secret]
	if !ok || !code.good(time.Now()) {
		c.mu.Unlock()
		writeJSON(w, 403, ErrInfo{Code: "bad_token", Message: "join token is invalid, used or expired; create a new one in the UI"})
		return
	}
	c.joinCodes[req.Secret] = joinCode{Expires: code.Expires, Node: req.Hostname, Used: time.Now()} // single use
	if old := c.rejoinLocked(req); old != nil {
		// The node it already was: its record, settings, pools and history stay, and so does its key.
		c.recordNodeEvent(old.ID, "joined", "Joined again with a new code and kept its identity", "")
		proof := joinProofOf("outpost-kept", old.KeyHash, req.Secret, old.ID, c.fingerprint)
		c.mu.Unlock()
		c.awaitRepin(old.ID)
		log.Printf("node %s (%s) joined again from %s and keeps its identity", old.ID, req.Hostname, r.RemoteAddr)
		writeJSON(w, 200, JoinResponse{NodeID: old.ID, Kept: true, Proof: proof})
		return
	}
	key := randHex(32)
	n := &NodeRec{ID: newID("nd"), KeyHash: hashSecret("node", key), Added: time.Now(), Name: req.Hostname}
	c.nodes[n.ID] = n
	c.saveNodesLocked()
	c.mu.Unlock()
	// The node keeps its key and its code is spent, so the answer waits until the key is on this disk too:
	// otherwise a full disk or a crash right now would leave a node that nobody knows after a restart.
	c.files.flush()
	if err := c.nodeKeySaved(n); err != nil {
		c.mu.Lock()
		delete(c.nodes, n.ID)
		c.joinCodes[req.Secret] = code // it can be used again
		c.saveNodesLocked()            // the list that waits to be saved must not hold it either
		c.mu.Unlock()
		log.Printf("node %s could not join: %v", req.Hostname, err)
		writeJSON(w, 500, ErrInfo{Code: "not_saved", Message: "the controller could not save the new node: " + err.Error() + ". Free some space on its disk and join again with the same code"})
		return
	}
	c.awaitRepin(n.ID)
	log.Printf("node %s (%s) joined from %s", n.ID, req.Hostname, r.RemoteAddr)
	writeJSON(w, 200, JoinResponse{NodeID: n.ID, NodeKey: key})
}

// nodeKeySaved reports whether the node list on disk has this node's key.
func (c *Controller) nodeKeySaved(n *NodeRec) error {
	b, err := os.ReadFile(c.nodesPath())
	if err != nil {
		return errors.New(explainErr(err))
	}
	if !bytes.Contains(b, []byte(n.KeyHash)) {
		return errors.New("its disk did not take the node list")
	}
	return nil
}

func (c *Controller) nodeFromBearer(r *http.Request) *NodeRec {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if key == "" {
		return nil
	}
	h := hashSecret("node", key)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.nodes {
		if subtle.ConstantTimeCompare([]byte(n.KeyHash), []byte(h)) == 1 {
			return n
		}
	}
	return nil
}

func (c *Controller) handleNodeWS(w http.ResponseWriter, r *http.Request) {
	n := c.nodeFromBearer(r)
	if n == nil {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			c.noteUnknownNode(r.RemoteAddr)
		}
		writeJSON(w, 401, ErrInfo{Code: "bad_key", Message: "unknown node key; the node may have been removed"})
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	// The library closes nothing when a read fails, and its finalizer never runs (the connection is part of a cycle):
	// without this every lost node connection kept its socket and about 20 KB until the controller was restarted.
	defer conn.CloseNow()
	conn.SetReadLimit(32 << 20)
	nc := &nodeConn{conn: conn, link: movingOf(r.Context()), addr: r.RemoteAddr, since: time.Now()}
	ctx := r.Context()

	// First message must be node.hello.
	_, msg, err := conn.Read(ctx)
	if err != nil {
		return
	}
	var env Envelope
	var hello Hello
	if json.Unmarshal(msg, &env) == nil && env.Type == "node.hello" && nodeBodyTooBig(env.Type, env.Body) {
		// About 20,000 model files. The node logs this reason each time it tries again, so it names the cure.
		log.Printf("node %s: refused, its report of %d MB is over the limit of %d MB", nodeInLog(displayName(n), n.ID), len(env.Body)>>20, nodeBodyLimit[env.Type]>>20)
		conn.Close(websocket.StatusPolicyViolation, "this node holds too many model files to report: remove some")
		return
	}
	if json.Unmarshal(msg, &env) != nil || env.Type != "node.hello" || json.Unmarshal(env.Body, &hello) != nil {
		conn.Close(websocket.StatusPolicyViolation, "expected node.hello")
		return
	}
	hello.clean() // another machine's numbers (nodemsg_clean.go)
	hello.Hostname = cleanHostname(hello.Hostname)
	proto, protoOK := negotiateProtocol(hello.Protocol)
	if !protoOK {
		_ = nc.send("node.welcome", Welcome{Accepted: false, Error: errf("unsupported_protocol", false, "controller speaks v%d", ProtocolVersion)})
		conn.Close(websocket.StatusPolicyViolation, "protocol")
		return
	}

	c.mu.Lock()
	if c.nodes[n.ID] != n {
		// Removed in the web UI after its key was checked and before this hello: it has no
		// record any more, so it is told to leave as a connected node is, not registered.
		c.mu.Unlock()
		_ = nc.send("node.remove", map[string]string{"reason": "removed in UI"})
		conn.Close(websocket.StatusPolicyViolation, "removed")
		return
	}
	if old := c.peekLiveLocked(n.ID).conn; old != nil {
		// Not under c.mu: Close waits up to 10 s for a peer that is often gone
		// (that is why the node reconnected), and c.mu stops the whole controller.
		c.markDropLocked(n.ID, old, dropReplaced, time.Now())
		go old.conn.Close(websocket.StatusGoingAway, "replaced by new connection")
	}
	hello.NodeID = n.ID
	if n.Hello != nil {
		if from, to, ok := followHostname(n, n.Hello.Hostname, hello.Hostname); ok {
			c.recordNodeEvent(n.ID, "renamed", "Host name changed from "+from+" to "+to, "")
		}
	}
	sameRun := n.Hello != nil && hello.RunID != "" && n.Hello.RunID == hello.RunID
	was, toldTrial := "", false
	if n.Hello != nil {
		was, toldTrial = n.Hello.AgentVersion, sameRun && n.Hello.TrialFailed == hello.TrialFailed
	}
	seenBefore := !c.peekLiveLocked(n.ID).lastSeen.IsZero()
	c.noteGPUsLocked(n.ID, n.Hello, &hello)
	n.Hello = &hello
	c.noteLoadingLocked(n, &hello)
	c.turnedDownHelloLocked(n.ID, &hello, sameRun)
	c.useStore().holds(n.ID, hello.Models) // copies it no longer has lose their use times (model_use.go)
	c.peekLiveLocked(n.ID).restarts = time.Time{}
	// A chat that lost this node mid-answer cooled it down so the retry went
	// elsewhere. A fresh connection is a new start: a one-node cluster must not
	// make chats wait out the rest of that time after a node restart.
	c.peekLiveLocked(n.ID).cooldown = time.Time{}
	// Its last heartbeat is from before it went away. After a crash that one says
	// the model is ready, while the node is still loading it again: a chat sent
	// before the first new heartbeat was refused with "no model is loaded". A copy,
	// because others may hold the old one.
	if old := c.peekLiveLocked(n.ID).hb; old != nil && old.InferenceRdy {
		hb := *old
		hb.InferenceRdy = false
		c.liveLocked(n.ID).hb = &hb
	}
	c.poolNodeBackLocked(n.ID, sameRun, seenBefore, hello.LoadedModel) // pool_rules.go
	// Only on the switch to "done": its time marks when the update finished
	// (the card's "updated" tag and plannedRestartLocked go by it), so a later
	// ordinary reconnect must not move it.
	if u := c.peekLiveLocked(n.ID).update; u != nil && u.State != "done" && updateArrived(was, hello.AgentVersion, u.Version) {
		c.liveLocked(n.ID).update = &UpdateStatus{Version: hello.AgentVersion, State: "done", Updated: time.Now()}
		c.recordNodeEvent(n.ID, "update", "Now on version "+hello.AgentVersion, "")
	}
	cutOff := c.updateCutOffLocked(n, &hello, sameRun)
	trialNote := ""
	if toldTrial {
		// The node says it in every hello of its run. Counted again, it stopped a later update that was under way
		// and put back a hold the owner had lifted. Only a restarted controller has to show it once more.
		if c.peekLiveLocked(n.ID).update == nil {
			c.showTrialFailedLocked(n.ID, hello.TrialFailed)
		}
	} else {
		trialNote = c.trialFailedLocked(n, hello.TrialFailed)
	}
	if (trialNote != "" || cutOff != "") && !c.updateNoteDueLocked(n.ID, time.Now()) {
		trialNote, cutOff = "", ""
	}
	mail := hello.RunID != "" && slices.Contains(hello.Features, linkFeature)
	var got int64
	if mail {
		got = c.openBoxLocked(n.ID, &hello)
		nc.behind = true
	} else {
		c.peekLiveLocked(n.ID).mail = nil
	}
	away := c.awayLocked(n.ID, &hello, n.AsleepSince != nil, time.Now())
	c.nodeAwakeLocked(n, time.Now()) // it may have been asleep (sleep.go); saved just below
	// From here others can find the connection and send on it (the pool keeper, a settings broadcast, a
	// waiting chat), but the node drops a connection whose first message is not the welcome. So the
	// connection's write lock is held until the welcome is written, right after c.mu is released: nobody
	// else has the pointer yet, and c.mu is not taken again while it is held.
	nc.mu.Lock()
	c.liveLocked(n.ID).conn = nc
	connected := nodeEvent{T: time.Now(), Kind: "connected", Text: "Connected, version " + hello.AgentVersion}
	if away != "" {
		connected.Text += ", " + away
		if hello.LinkStory != "" {
			connected.Detail = "The node's side: " + cleanLine(hello.LinkStory)
		}
	}
	name := displayName(n)
	c.recordNodeEventAt(n.ID, connected)
	c.liveLocked(n.ID).lastSeen = time.Now()
	n.LastAddr = nc.addr
	seen := c.peekLiveLocked(n.ID).lastSeen
	n.LastSeenAt = &seen
	c.saveNodesSoonLocked()
	// Jobs the controller thinks are running but the node doesn't list are lost.
	running := map[string]bool{}
	for _, id := range hello.RunningJobs {
		running[id] = true
	}
	for _, j := range c.jobs {
		if j.NodeID == n.ID && j.active() && j.stop {
			// Stopped while the node was away, or on a link that was dead already: it may not have heard of that.
			// Ended here, the job is an orphan below when the node still has it, and is cancelled there.
			c.finishJobLocked(j, "cancelled", nil)
			continue
		}
		if j.NodeID == n.ID && j.active() && !running[j.ID] {
			why := "%s restarted and no longer had this job"
			if sameRun {
				why = "the connection to %s was lost, and with it this job"
			} else if hello.RunID == "" { // too old to say which it was
				why = "%s lost its connection or restarted, and with it this job"
			}
			c.finishJobLocked(j, "lost", errf("lost", true, why, displayName(n)))
		}
	}
	// Jobs the node still runs but the controller no longer tracks (it
	// restarted, or gave up on them) have nobody waiting for their result.
	// Cancel them so a resumed task does not queue behind its own old call.
	orphans := orphanJobsLocked(c.jobs, hello.RunningJobs)
	settings := c.nodeSettingsLocked(n)
	c.mu.Unlock()
	welcome, welcomeErr := newEnvelope("node.welcome", Welcome{Accepted: true, Protocol: proto, Settings: settings, Mail: mail, Got: got, Line: c.startLine()})
	if welcomeErr == nil {
		welcomeErr = nc.writeHeld(welcome)
	}
	nc.mu.Unlock()
	c.sawLine(n.ID, name, hello.SawLine)
	if away != "" {
		log.Printf("node %s (%s/%s) connected from %s, %s", nodeInLog(name, n.ID), hello.OS, hello.Arch, r.RemoteAddr, away)
	} else {
		log.Printf("node %s (%s/%s) connected from %s", nodeInLog(name, n.ID), hello.OS, hello.Arch, r.RemoteAddr)
	}
	c.clearRepin(n.ID)
	if trialNote != "" {
		go c.deliverNotification("update_failed", "Update rolled back", trialNote, "")
	}
	if cutOff != "" {
		go c.deliverNotification("update_failed", "Update failed", cutOff, "")
	}

	var readErr error
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("handleNodeWS", p)()
		}

		go c.mcpEndNode(n.ID, nc, nil, "the connection to its node was lost")
		c.mu.Lock()
		if c.peekLiveLocked(n.ID).conn == nc {
			c.hearLocked(n.ID, nc)
			c.peekLiveLocked(n.ID).conn = nil
			c.saveLastSeenLocked(n.ID, 0)
		}
		planned := plannedRestartLocked(c.peekLiveLocked(n.ID).update, c.peekLiveLocked(n.ID).restarts, websocket.CloseStatus(readErr), time.Now())
		asleep := n.AsleepSince != nil && c.peekLiveLocked(n.ID).conn == nil
		c.markDropLocked(n.ID, nc, dropClosed, time.Now())
		drop, name := nc.drop, nodeInLog(displayName(n), n.ID)
		reason := drop.reason
		switch {
		case asleep:
			reason = dropSleep
		case planned:
			reason = dropPlanned
		}
		removed := c.nodes[n.ID] != n
		if !removed {
			w := c.whyLocked(n.ID)
			w.drops[reason]++
			if drop.reason != dropReplaced { // a replaced connection is noticed late: a newer drop may have been noted already
				w.lastDrop = ""
				if reason == drop.reason {
					w.lastDrop = drop.text
				}
			}
		}
		c.mu.Unlock()
		if removed { // its history was deleted with it
			log.Printf("node %s disconnected after it was removed", name)
			return
		}
		if asleep {
			log.Printf("node %s closed its connection to go to sleep", name)
			return
		}
		if planned {
			log.Printf("node %s disconnected for a planned restart", name)
			return
		}
		errText := ""
		if reason == dropClosed && readErr != nil {
			if errText = linkErr(readErr); errText == "EOF" { // the plain end of the connection: "cut" says it
				errText = ""
			}
		}
		log.Printf("node %s disconnected: %s", name, joinParts(drop.text, errText, drop.detail))
		if !controllerClosing.Load() {
			c.recordHealth(n.ID, "disconnect")
			c.recordNodeEventAt(n.ID, nodeEvent{T: drop.at, Kind: "disconnected", Text: drop.text, Error: errText, Detail: drop.detail})
		}
	}()

	if welcomeErr != nil {
		readErr = welcomeErr
		conn.CloseNow()
		return
	}
	if mail {
		go c.keepAlive(ctx, n.ID, hello.RunID, nc, aliveEvery)
	}
	c.mcpNodeUp(n.ID, nc, hello.Features)
	for _, id := range orphans {
		log.Printf("node %s: cancelling job %s left over from before a controller restart", n.ID, id)
		_ = nc.send("job.cancel", JobCancel{JobID: id, Reason: "controller restarted"})
	}

	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			readErr = err
			return
		}
		var env Envelope // a fresh one each time: a message without a body must not inherit the last one's
		if json.Unmarshal(msg, &env) != nil {
			continue
		}
		if env.Type == "node.sleep_request" {
			// Answered here, not in handleNodeMessage: only the node's current
			// connection may ask, never a request left over on a replaced one.
			c.mu.Lock()
			c.sleepRequestLocked(n.ID, nc, time.Now())
			c.mu.Unlock()
			continue
		}
		if strings.HasPrefix(env.Type, "mcp.") {
			c.mcpFromNode(n.ID, &env)
			continue
		}
		if env.Type == "node.mail_sent" {
			c.mu.Lock()
			nc.behind = false
			c.mu.Unlock()
			continue
		}
		if mail && env.Seq > 0 {
			c.handleNodeMail(n.ID, hello.RunID, &env)
			continue
		}
		c.handleNodeMessage(n.ID, &env)
	}
}

func (c *Controller) handleNodeMessage(nodeID string, env *Envelope) {
	res := c.readResult(nodeID, env)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handleNodeMessageLocked(nodeID, env, res)
}

// readResult is a job's result, read before c.mu is taken: one can be many megabytes, and while it was read under the
// lock no page, no other node and no sign of life to this one (keepAlive) got through. nil for any other message and
// for one that cannot be read.
type readResult struct {
	JobResult
	exec  *ExecOutput
	infer *InferenceOutput
}

func (c *Controller) readResult(nodeID string, env *Envelope) *readResult {
	if env.Type != "job.result" || nodeBodyTooBig(env.Type, env.Body) {
		return nil
	}
	r := &readResult{}
	if json.Unmarshal(env.Body, &r.JobResult) != nil {
		return nil
	}
	c.mu.Lock()
	kind := ""
	if j := c.jobs[r.JobID]; j != nil && j.NodeID == nodeID && j.Ended == nil {
		kind = j.Kind // never changes
	}
	c.mu.Unlock()
	if len(r.Output) == 0 {
		return r
	}
	switch kind {
	case "exec":
		var eo ExecOutput
		if json.Unmarshal(r.Output, &eo) == nil {
			clampFloats(&eo)
			r.exec = &eo
		}
	case "inference":
		var io InferenceOutput
		if json.Unmarshal(r.Output, &io) == nil {
			io.clean()
			r.infer = &io
		}
	}
	return r
}

// handleNodeMail handles a numbered report unless the controller has it already. Taking its number and acting on it
// are one step: a replaced connection's reader may still hold report 7 when the new connection brings 8, and an old
// "loading" must not land after the "done" that followed it.
func (c *Controller) handleNodeMail(nodeID, run string, env *Envelope) {
	res := c.readResult(nodeID, env)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.takeMailLocked(nodeID, run, env.Seq) {
		c.handleNodeMessageLocked(nodeID, env, res)
	}
}

// handleNodeMessageLocked acts on a message; res is what readResult made of it.
func (c *Controller) handleNodeMessageLocked(nodeID string, env *Envelope, res *readResult) {
	if c.nodes[nodeID] == nil {
		return // removed in the web UI: its connection stays open for a moment, and must not bring its records back
	}
	c.liveLocked(nodeID).lastSeen = time.Now()
	if nodeBodyTooBig(env.Type, env.Body) {
		log.Printf("node %s: ignoring a %s of %d bytes", nodeID, env.Type, len(env.Body))
		return
	}
	switch env.Type {
	case "node.answer":
		c.deliverAnswer(nodeID, env.Body)
	case "node.repin_ack":
		var a struct {
			Fingerprint string `json:"fingerprint"`
		}
		if json.Unmarshal(env.Body, &a) == nil && c.repinAcks != nil {
			c.repinAcks[nodeID] = a.Fingerprint
		}
	case "node.heartbeat":
		var hb Heartbeat
		if json.Unmarshal(env.Body, &hb) == nil {
			hb.clean() // another machine's numbers: brought into range once, here (nodemsg_clean.go)
			hb.recv = time.Now()
			c.noteRestLocked(nodeID, c.peekLiveLocked(nodeID).hb, &hb)
			c.liveLocked(nodeID).hb = &hb
			c.notePicturesLocked(nodeID, &hb)
			if hb.InferenceRdy && hb.LoadedModel == c.peekLiveLocked(nodeID).loading {
				c.loadingEndedLocked(nodeID)
			}
			c.nodeWake.fire() // the node may have become ready or free: chats waiting for one look again now
			c.noteModelUseLocked(nodeID, &hb)
			c.recordHistLocked(nodeID, &hb, time.Now())
			c.noteTroubleLocked(nodeID, &hb)
			c.noteNewBuildLocked(nodeID, &hb)
			c.noteGPUUnusedLocked(nodeID, &hb)
			if !env.TS.IsZero() {
				c.liveLocked(nodeID).setSkew(time.Until(env.TS))
			}
			c.nudgeResume()
			if n := c.nodes[nodeID]; hb.Engine != "" && !hb.EngineManaged && n != nil && (len(n.Pool) > 0 || n.LoadPrefs != nil) {
				// Its owner attached a model server: the model Outpost kept loaded there is gone, so
				// forget it and let the helpers of its pool, if it had one, stop lending.
				pool := c.poolEndsLocked(nodeID)
				n.LoadPrefs = nil
				c.saveNodesLocked()
				if len(pool) > 0 {
					go c.releaseHelpers(pool, nil) // takes c.mu itself
				}
			}
			if hb.RPCEndpoint != "" && (!c.poolingOnLocked() || c.lendingToLocked(nodeID) == "") {
				// A node is still lending (it resumed after a restart) while pooling is off, or while no
				// pool names it: its pool was unloaded or changed while it was offline, so nobody told it
				// to stop. A pool is written to its main node's record before its helpers are started
				// (handleLoadModel) and kept while the pool keeper retries, so a helper being set up is
				// never stopped here.
				if nc := c.peekLiveLocked(nodeID).conn; nc != nil {
					name := nodeID // not c.nodeLabel: c.mu is held here, and taking it again stops the whole controller
					if n := c.nodes[nodeID]; n != nil {
						name = displayName(n)
					}
					why := "pooling is off"
					if c.poolingOnLocked() {
						why = "no pool uses it"
					}
					log.Printf("%s: telling %s to stop lending memory", why, name)
					go nc.send("rpc.stop", struct{}{})
				}
			}
		}
	case "job.output":
		var o JobOutput
		if json.Unmarshal(env.Body, &o) != nil {
			return
		}
		j := c.jobs[o.JobID]
		if j == nil || j.NodeID != nodeID {
			return // only the node a job was sent to may report on it, and never on a job nobody knows
		}
		taskLive.jobOutput(o)
		c.genJobOutput(o)
		if j.Status == "dispatched" {
			j.Status = "running"
		}
		if o.Data == "" {
			return // it would take room and say nothing
		}
		// Once cut, a short piece that still fits is not put behind the gap. A node's stream names are short words.
		if j.Truncated || j.OutBytes+len(o.Data) > maxJobOutputBytes || len(j.Chunks) >= maxJobOutputChunks || len(o.Stream) > 32 {
			j.Truncated = true
			return
		}
		j.OutBytes += len(o.Data)
		j.Chunks = append(j.Chunks, outChunk{o.Seq, o.Stream, o.Data})
	case "job.result":
		if res == nil {
			return
		}
		j := c.jobs[res.JobID]
		if j == nil || j.NodeID == nodeID && (j.Status == "lost" || j.Status == "cancelled") {
			go c.releaseJobFiles(nodeID, &res.JobResult) // nobody will fetch its big files: the node deletes them now
		}
		if j == nil || j.NodeID != nodeID {
			return // only the node a job was sent to may report on it
		}
		if j.Ended != nil {
			// Given up as lost, or reported once already: whoever waited has had that answer and has acted on it
			// (finishJobLocked), so a result that arrives late, with what a node kept through a cut, changes nothing.
			return
		}
		switch res.Status {
		case "succeeded", "failed", "cancelled", "timed_out", "lost":
		default: // a job that has ended must not count as running for good
			res.Status = "failed"
		}
		j.Result = &res.JobResult
		if res.exec != nil {
			j.ExecOutput = res.exec
		}
		if res.infer != nil {
			j.Inference = res.infer
		}
		c.bringJobFilesLocked(j)
		c.finishJobLocked(j, res.Status, nil)
	case "node.hello_update":
		var h Hello
		if json.Unmarshal(env.Body, &h) == nil {
			h.clean()
			if n := c.nodes[nodeID]; n != nil {
				h.NodeID = nodeID
				h.Hostname = cleanHostname(h.Hostname) // as at connect: the name is shown and logged
				c.noteGPUsLocked(nodeID, n.Hello, &h)
				if n.Hello != nil {
					if from, to, ok := followHostname(n, n.Hello.Hostname, h.Hostname); ok {
						c.recordNodeEvent(nodeID, "renamed", "Host name changed from "+from+" to "+to, "")
					}
				}
				n.Hello = &h
				if !slices.Contains(h.Ops, opKey("model.load", c.peekLiveLocked(nodeID).loading)) {
					c.loadingEndedLocked(nodeID)
				}
				c.turnedDownHelloLocked(nodeID, &h, true)
				c.useStore().holds(nodeID, h.Models)
				c.saveNodesSoonLocked()
			}
		}
	case "node.op_status":
		var st OpStatus
		if json.Unmarshal(env.Body, &st) == nil {
			clampFloats(&st)
			c.recordNodeOpLocked(nodeID, st)
			if st.Op == "model.adopt" && st.State == "done" && c.peekLiveLocked(nodeID).adopts[st.Target] {
				delete(c.peekLiveLocked(nodeID).adopts, st.Target)
				c.recordNodeAdoptLocked(foundModel{Node: nodeID, Name: st.Target})
			}
		}
	case "node.update_status":
		var us UpdateStatus
		if json.Unmarshal(env.Body, &us) == nil {
			us.Updated = time.Now()
			prev := c.peekLiveLocked(nodeID).update
			c.liveLocked(nodeID).update = &us
			if prev == nil || prev.State != us.State {
				name := nodeID
				if n := c.nodes[nodeID]; n != nil {
					name = displayName(n)
				}
				log.Printf("node %s update %s: %s %s", nodeInLog(name, nodeID), us.Version, us.State, us.Error)
				if us.State == "failed" {
					c.recordNodeEvent(nodeID, "update_failed", "Update to "+us.Version+" failed", us.Error)
					if c.updateNoteDueLocked(nodeID, time.Now()) {
						go c.deliverNotification("update_failed", "Update failed", fmt.Sprintf("%s could not switch to v%s: %s", name, us.Version, firstNonEmpty(us.Error, "no reason given")), "")
					}
				}
			}
		}
	case "ws.closed":
		var wc WSClosed
		if json.Unmarshal(env.Body, &wc) != nil {
			return
		}
		for _, j := range c.jobs {
			if j.NodeID == nodeID && (j.workspace == wc.WorkspaceID || "ws_"+j.ID == wc.WorkspaceID) {
				wc := wc
				j.Cleaned = &wc
			}
		}
	}
}

func (c *Controller) finishJobLocked(j *JobRec, status string, e *ErrInfo) {
	if j.Ended == nil { // a result that comes twice counts once
		c.countJobLocked(j, status)
	}
	j.Status = status
	now := time.Now()
	j.Ended = &now
	if e != nil && j.Result == nil {
		j.Result = &JobResult{JobID: j.ID, Status: status, Error: e, EndedAt: now}
	}
	j.notifyWaiter()
	j.srcs = nil
	if j.dropped { // what it worked for was deleted meanwhile (forget.go)
		c.dropJobLocked(j.ID)
	}
}

// lastSeenOfLocked is when the node was last connected: this run's value if it
// has connected since the controller started, else the time saved in nodes.json.
func (c *Controller) lastSeenOfLocked(id string) (time.Time, bool) {
	if t := c.peekLiveLocked(id).lastSeen; !t.IsZero() {
		return t, true
	}
	if n := c.nodes[id]; n != nil && n.LastSeenAt != nil {
		return *n.LastSeenAt, true
	}
	return time.Time{}, false
}

// saveLastSeenLocked writes the node's current last-seen time into its record
// and saves nodes.json when it moved by at least minStep.
func (c *Controller) saveLastSeenLocked(id string, minStep time.Duration) {
	n, t := c.nodes[id], c.peekLiveLocked(id).lastSeen
	if n == nil || t.IsZero() {
		return
	}
	if n.LastSeenAt != nil && !isDue(*n.LastSeenAt, t, minStep) {
		return
	}
	n.LastSeenAt = &t
	c.saveNodesSoonLocked()
}

const lastSeenSaveEvery = 5 * time.Minute

// offlineSweeper drops connections that stop heartbeating and marks their jobs lost after 60 s.
func (c *Controller) offlineSweeper() {
	for range time.Tick(5 * time.Second) {
		c.sweepOnce(time.Now())
	}
}

// sweepOnce is one pass of the offline sweeper.
func (c *Controller) sweepOnce(now time.Time) {
	c.mu.Lock()
	// Keep the saved times fresh, so a controller crash or reboot loses at most a few minutes: when one node's is due, all
	// are brought up to date. Each at its own moment would write the whole list again for every node in turn, without end.
	step := lastSeenSaveEvery
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		if n := c.nodes[id]; n != nil && (n.LastSeenAt == nil || isDue(*n.LastSeenAt, c.peekLiveLocked(id).lastSeen, lastSeenSaveEvery)) {
			step = 0
			break
		}
	}
	for id, lv := range c.lives {
		nc := lv.conn
		if nc == nil {
			continue
		}
		c.hearLocked(id, nc)
		if now.Sub(c.peekLiveLocked(id).lastSeen) > 3*heartbeatSeconds*time.Second {
			name := id
			if n := c.nodes[id]; n != nil {
				name = displayName(n)
			}
			log.Printf("node %s missed 3 heartbeats; closing", nodeInLog(name, id))
			c.markDropLocked(id, nc, dropTimeout, now)
			// Close in the background: its close handshake waits up to 10 s
			// for a node that has stopped answering, and holding c.mu that
			// long froze the web UI and every other node whenever one died.
			go nc.conn.Close(websocket.StatusGoingAway, "heartbeat timeout")
			c.peekLiveLocked(id).conn = nil
			c.saveLastSeenLocked(id, 0)
		} else {
			c.saveLastSeenLocked(id, step)
		}
	}
	for _, j := range c.jobs {
		if !j.active() {
			continue
		}
		if online := c.peekLiveLocked(j.NodeID).conn != nil; !online && now.Sub(c.peekLiveLocked(j.NodeID).lastSeen) > 60*time.Second {
			c.finishJobLocked(j, "lost", errf("lost", true, "node offline for more than 60 s"))
		}
	}
	tell := c.sweepOverdueJobsLocked()
	c.sweepJobFilesLocked()
	c.sweepSleepLocked(now)
	c.sweepOfflineNodes(now)
	maps.DeleteFunc(c.joinCodes, func(_ string, j joinCode) bool { return j.over(now) })
	c.sweepAuthLocked(now)
	c.mu.Unlock()
	for _, f := range tell {
		go f() // a write to a node may take up to writeStuck
	}
}

// updateNoteEvery is the least time between two "update failed" notifications about one node. The node's history
// lists every failure; a node that fails, reports and reconnects in a loop must not fill the owner's phone.
const updateNoteEvery = 10 * time.Minute

// updateNoteDueLocked says whether a failed update of this node may be notified now, and notes that it was. c.mu held.
func (c *Controller) updateNoteDueLocked(id string, now time.Time) bool {
	if t := c.peekLiveLocked(id).updateTold; !t.IsZero() && now.Sub(t) < updateNoteEvery {
		return false
	}
	c.liveLocked(id).updateTold = now
	return true
}

// trialFailedLocked records that a node tried an update, could not connect on
// it and went back on its own (update_trial.go): the Updates page shows why,
// and that version is held so an automatic install does not send it again.
// report is "<failed version>\n<message>". Returns the line to notify with.
func (c *Controller) trialFailedLocked(n *NodeRec, report string) string {
	sent := c.peekLiveLocked(n.ID).update // what the controller last sent this node, if this run of it sent anything
	failedVer, msg := c.showTrialFailedLocked(n.ID, report)
	if msg == "" {
		return ""
	}
	// A node cannot hold back a version nobody has sent: only the controller's own or an older one, or the version this
	// controller sent to this very node. Nodes update before the controller, so the version a first node tried and left
	// is newer than the controller's, and without the second case it was sent again at every automatic check.
	if sent != nil && sent.Version == failedVer && sent.State != "failed" || compareVersions(failedVer, Version) <= 0 {
		c.holdAfterRollbackLocked(failedVer)
	}
	log.Printf("node %s: %s", nodeInLog(displayName(n), n.ID), msg)
	return displayName(n) + ": " + msg
}

// updateArrived reports whether a node that ran was and now runs is did what the switch to version asked of it. After a
// rollback that did not happen the node is still higher than the version asked for, which is not "updated".
func updateArrived(was, is, version string) bool {
	if was != "" && compareVersions(version, was) < 0 {
		return is != was
	}
	return compareVersions(is, version) >= 0
}

// updateCutOffLocked ends an update or rollback that a node was busy with when it was switched off or restarted: it is
// back in a new run on another version than the one asked for, and nobody goes on with it. Without this the update just
// vanished from the page after ten minutes, and an update of all nodes waited for the node in vain. A node that says
// itself why it went back is left to trialFailedLocked. Returns the line to notify with.
func (c *Controller) updateCutOffLocked(n *NodeRec, hello *Hello, sameRun bool) string {
	u := c.peekLiveLocked(n.ID).update
	if u == nil || u.State == "done" || u.State == "failed" || hello.RunID == "" || sameRun || hello.TrialFailed != "" {
		return ""
	}
	msg := "The machine or its node restarted before this was finished. It still runs v" + hello.AgentVersion + "; start it again."
	c.liveLocked(n.ID).update = &UpdateStatus{Version: u.Version, State: "failed", Error: msg, Updated: time.Now()}
	c.recordNodeEvent(n.ID, "update_failed", "Update to "+u.Version+" failed", msg)
	log.Printf("node %s: the switch to %s was cut off by a restart", nodeInLog(displayName(n), n.ID), u.Version)
	return displayName(n) + " could not switch to v" + u.Version + ": " + msg
}

// showTrialFailedLocked puts such a report on the Updates page. Both results are empty when it is not a report.
func (c *Controller) showTrialFailedLocked(id, report string) (version, msg string) {
	version, msg, _ = strings.Cut(report, "\n")
	if version == "" || msg == "" {
		return "", ""
	}
	msg = clipBytes(msg, 300)
	c.liveLocked(id).update = &UpdateStatus{Version: version, State: "failed", Error: msg, Updated: time.Now()}
	return version, msg
}

// autoNodeName is the name Outpost gives a node whose machine is called host:
// the host name itself, or "host (controller)" for the built-in node.
func autoNodeName(n *NodeRec, host string) string {
	if n.Local {
		return strings.TrimSpace(host + " (controller)")
	}
	return host
}

// followHostname renames a node whose machine was renamed. The name only follows
// the host name while it still is the automatic one for the host name the node
// reported last time: a name the owner typed (or passed to join with --name) is
// never changed. It reports the old and new name when it renamed the node.
func followHostname(n *NodeRec, prevHost, newHost string) (from, to string, ok bool) {
	prevHost, newHost = strings.TrimSpace(prevHost), strings.TrimSpace(newHost)
	if prevHost == "" || newHost == "" || n.Name == "" || prevHost == newHost {
		return "", "", false
	}
	if !strings.EqualFold(n.Name, autoNodeName(n, prevHost)) {
		return "", "", false
	}
	from, to = n.Name, autoNodeName(n, newHost)
	if from == to {
		return "", "", false
	}
	n.Name = to
	return from, to, true
}

// maxHostnameRunes caps the host name a node reports. Real host names (a full DNS name) are at most 253 bytes.
const maxHostnameRunes = 253

// cleanHostname tidies the host name a node reports at join and on every connect. It becomes the node's name,
// goes into the node history, logs and the cluster tools' text, and since #643 a node changes it at will, so
// control and formatting characters (line breaks, bidi overrides) are dropped and the length is capped.
func cleanHostname(s string) string { return cleanText(s, maxHostnameRunes) }

// cleanLine makes one tidy line of a text a node reports, for the history and the log.
func cleanLine(s string) string {
	return cleanText(strings.Join(strings.Fields(s), " "), nodeEventsErrMax)
}

// cleanText drops control and formatting characters, and what is past limit characters.
func cleanText(s string, limit int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			continue
		}
		if n++; n > limit {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
