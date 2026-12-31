package main

// Loading, unloading and cleaning models on nodes. Split out of controller_models.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

// ---------- node model operations ----------

type nodeOpView struct {
	OpStatus
	Updated time.Time `json:"updated"`
	// LastFailure survives the "preparing" and "downloading" states of the
	// retries that follow a failure, so the node card keeps showing one steady
	// message (and stays under "Needs attention") until a load succeeds.
	LastFailure *opFailure `json:"last_failure,omitempty"`
	// The run of the node's program and the connection when this was noted, for watchOpLocked.
	run  string
	conn *nodeConn
}

type opFailure struct {
	Op    string    `json:"op"`
	Error string    `json:"error"`
	At    time.Time `json:"at"`
	Count int       `json:"count"`
}

func (c *Controller) setNodeOp(nodeID string, st OpStatus) {
	c.mu.Lock()
	if st.Op == "model.push" && st.State == "downloading" {
		c.liveLocked(nodeID).gaveUp = "" // asked for again
	}
	c.recordNodeOpLocked(nodeID, st)
	c.mu.Unlock()
}

// recordNodeOpLocked stores a node's operation state and notifies when a model
// download or load first fails.
func (c *Controller) recordNodeOpLocked(nodeID string, st OpStatus) {
	defer c.opWake.fire()
	prev := c.peekLiveLocked(nodeID).op
	if st.Op == "model.load" && st.Target == c.peekLiveLocked(nodeID).loading && (st.State == "ready" || st.State == "done" || st.State == "failed") {
		c.loadingEndedLocked(nodeID)
	}
	if st.Op == "model.load" && st.State == "failed" && (st.Error == opReplaced || c.refusedForAnswersLocked(nodeID, st)) {
		// The node says a newer request replaced this load, or it is still answering and is told again. It ends this load's waiter (through opFinal) but is
		// no failure to show, count or notify about, and it must not overwrite what another operation shows now.
		c.liveLocked(nodeID).finals()[opKey(st.Op, st.Target)] = st
		if prev != nil && prev.Op == st.Op && prev.Target == st.Target { // only the card of that same load, so it does not stay on "loading"
			c.liveLocked(nodeID).op = &nodeOpView{OpStatus: st, Updated: time.Now(), LastFailure: prev.LastFailure}
		}
		return
	}
	if lv := c.peekLiveLocked(nodeID); st.Op == "model.push" && st.State == "failed" && lv.gaveUp == st.Target && st.Target != "" {
		// The person unloaded, or loaded something else, while it was copied from other nodes (copyFromPeers).
		lv.gaveUp = ""
		lv.finals()[opKey(st.Op, st.Target)] = st
		if prev != nil && prev.Op == st.Op && prev.Target == st.Target {
			lv.op = nil
		}
		return
	}
	view := &nodeOpView{OpStatus: st, Updated: time.Now(), run: c.runOfLocked(nodeID), conn: c.peekLiveLocked(nodeID).conn}
	if prev != nil {
		view.LastFailure = prev.LastFailure
	}
	if prev == nil || prev.State != st.State || prev.Op != st.Op || prev.Target != st.Target {
		switch {
		case st.Op == "model.load" && (st.State == "ready" || st.State == "done"):
			c.recordNodeEvent(nodeID, "load", "Loaded "+st.Target, "")
			c.loadWorkedLocked(nodeID, st.Target)
		case st.State == "failed" && (st.Op == "model.load" || st.Op == "runtime" || st.Op == "model.fetch" || st.Op == "model.push"):
			c.recordNodeEvent(nodeID, "load_failed", opEventText(st), st.Error)
			if st.Op == "model.load" && c.nodes[nodeID] != nil {
				c.whyLocked(nodeID).loadFailures++
			}
		case st.Op == "model.unload" && (st.State == "ready" || st.State == "done"):
			c.recordNodeEvent(nodeID, "unload", "Model unloaded", "")
		}
	}
	switch {
	case st.State == "failed" && (st.Op == "model.load" || st.Op == "model.push" || st.Op == "runtime" || st.Op == "model.fetch"):
		f := &opFailure{Op: st.Op, Error: st.Error, At: time.Now(), Count: 1}
		if view.LastFailure != nil {
			f.Count = view.LastFailure.Count + 1
		}
		view.LastFailure = f
	case st.Op == "model.load" && (st.State == "ready" || st.State == "done"), st.Op == "model.unload", st.Op == "model.remove":
		view.LastFailure = nil
	}
	c.liveLocked(nodeID).op = view
	key := opKey(st.Op, st.Target)
	switch st.State {
	case "done", "ready", "failed", "paused":
		c.liveLocked(nodeID).finals()[key] = st
	default:
		delete(c.peekLiveLocked(nodeID).opFinal, key) // a new run of this operation: its old result is stale
	}
	if st.State != "failed" || !(st.Op == "model.load" || st.Op == "model.push" || st.Op == "runtime") {
		return
	}
	if prev != nil && prev.State == "failed" && prev.Op == st.Op && prev.Target == st.Target {
		return
	}
	name := nodeID
	if n := c.nodes[nodeID]; n != nil {
		name = displayName(n)
	}
	verb := map[string]string{"model.load": "Loading", "model.push": "Copying", "runtime": "Installing llama.cpp"}[st.Op]
	if verb == "" {
		verb = "Getting"
	}
	go c.deliverNotification("model_failed", "Model failed", fmt.Sprintf("%s %s on %s failed: %s", verb, st.Target, name, firstNonEmpty(st.Error, "no reason given")), "")
	if st.Op != "runtime" { // llama.cpp installs are not "a model fails to load"
		c.fireEvent(ctlEvent{Kind: "model_failed", Node: nodeID, Text: fmt.Sprintf("%s %s on %s failed", verb, st.Target, name)})
	}
}

func opKey(op, target string) string { return op + "\x00" + target }

// opResultLocked is the newest status of op/target on a node: the node's current status when it
// is for that operation, else the last final status recorded for it (another operation on the
// same node may have replaced the current one before its waiter looked). c.mu must be held.
func (c *Controller) opResultLocked(nodeID, op, target string) *OpStatus {
	if st := c.peekLiveLocked(nodeID).op; st != nil && st.Op == op && st.Target == target {
		s := st.OpStatus
		return &s
	}
	if f, ok := c.peekLiveLocked(nodeID).opFinal[opKey(op, target)]; ok {
		return &f
	}
	return nil
}

// waitNodeOp waits until the node reports a final state for op/target.
func (c *Controller) waitNodeOp(ctx context.Context, nodeID, op, target string, timeout time.Duration) error {
	return c.waitNodeOpState(ctx, nodeID, op, target, timeout, "done", "ready")
}

// waitNodeOpState is waitNodeOp with the states that count as success named by the caller.
// errDownloadPaused ends a wait for a node's download that was paused (model.fetch.stop).
var errDownloadPaused = errors.New("the download was paused")

func (c *Controller) waitNodeOpState(ctx context.Context, nodeID, op, target string, timeout time.Duration, okStates ...string) error {
	deadline := time.Now().Add(timeout)
	c.mu.Lock()
	watch := c.watchOpLocked(nodeID, op, target)
	c.mu.Unlock()
	for time.Now().Before(deadline) {
		woke := c.opWake.wait() // before the look below, so a report that lands in between still wakes us
		c.mu.Lock()
		st := c.opResultLocked(nodeID, op, target)
		gone := c.goneLocked(watch, time.Now())
		c.mu.Unlock()
		if st != nil {
			if st.State == "failed" {
				return errors.New(st.Error)
			}
			if st.State == "paused" {
				return errDownloadPaused
			}
			for _, ok := range okStates {
				if st.State == ok {
					return nil
				}
			}
		}
		if gone != nil {
			return gone
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-woke: // the node reported something: look again at once
		case <-time.After(time.Second): // backstop, and how going offline is noticed
		}
	}
	return fmt.Errorf("timed out waiting for %s", op)
}

// reclaimFor says which models a node may delete to make room for target.
// Tier 1 (Names): ones this controller holds a ready copy of. Tier 2 (Direct):
// ones downloaded straight from Hugging Face, which the node can fetch again;
// the node uses them only after tier 1. Models the controller does not know
// are never offered, nor are those of the node's load settings (keptModels), and neither is one that cannot be had again now: its network
// folder is offline, or it would have to come from the internet in Local-only mode. Enabled (the disk-full cleanup) follows the Settings
// option; the lists are filled either way because a node's storage limit
// (node_storage.go) has its own per-node choice and uses them too.
func (c *Controller) reclaimFor(nodeID, target string) *Reclaim {
	c.mu.Lock()
	defer c.mu.Unlock()
	rp := &Reclaim{Enabled: !c.settings.AutoFreeOff}
	n := c.nodes[nodeID]
	if n == nil || n.Hello == nil || (!rp.Enabled && n.StorageLimitGB <= 0) {
		return rp
	}
	rp.Names, rp.Direct, _ = c.reclaimableLocked(n, target)
	return rp
}

// reclaimableLocked lists the models on a node that it may remove to make room
// for target (see reclaimFor), and their total size. c.mu must be held.
func (c *Controller) reclaimableLocked(n *NodeRec, target string) (names, direct []string, total int64) {
	if n == nil || n.Hello == nil {
		return nil, nil, 0
	}
	keep := n.keptModels() // also what goes back on the node after a loan, and the model whose draft is being fetched
	for _, sm := range n.Hello.Models {
		m := c.models[sm.Name]
		if m == nil || sm.Name == target || len(m.Files) == 0 || m.Pinned || keep[sm.Name] {
			continue // a pinned model is never removed to make room
		}
		if m.Offline || m.CheckCopies && filesDiffer(m.Files, sm.Files) {
			continue // the network folder it is kept in does not respond, or this is another file under that name (model_other_copy.go)
		}
		if m.Storage == "direct" {
			if !c.settings.LocalOnly && m.Repo != "" && len(m.HFFiles) == len(m.Files) {
				direct = append(direct, sm.Name)
				total += sm.Bytes
			}
		} else if m.Status == "ready" {
			names = append(names, sm.Name)
			total += sm.Bytes
		}
	}
	return names, direct, total
}

func (c *Controller) nodeHasModel(nodeID, name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[nodeID]
	if n == nil || n.Hello == nil {
		return false
	}
	for _, m := range n.Hello.Models {
		if m.Name == name {
			return true
		}
	}
	return false
}

// loadClaimHook is called between the first checks of a load request and its claim (tests only).
var loadClaimHook func()

// argList is a program's arguments: one text, as the load dialog sends it, or a list, as a node's saved load settings
// (load_prefs) have it.
type argList []string

func (a *argList) UnmarshalJSON(b []byte) error {
	var s string
	if len(b) > 0 && b[0] == '[' {
		var list []string
		err := json.Unmarshal(b, &list)
		*a = list
		return err
	}
	err := json.Unmarshal(b, &s)
	*a = strings.Fields(s)
	return err
}

// handleLoadModel runs the whole pipeline for a node in the background:
// make sure llama.cpp is installed, push the model if missing, then load it.
func (c *Controller) handleLoadModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name      string   `json:"name"`
		Ctx       int      `json:"ctx"`
		GPULayers string   `json:"gpu_layers"`
		Threads   int      `json:"threads"`
		ExtraArgs argList  `json:"extra_args"`
		Pool      []string `json:"pool"` // helper node IDs that lend their memory
		CacheType string   `json:"cache_type"`
		FlashAttn string   `json:"flash_attn"`
		Draft     string   `json:"draft"`
		Parallel  int      `json:"parallel"`
		CPUMoe    string   `json:"cpu_moe"`
		SplitMode string   `json:"split_mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil || req.Name == "" {
		msg := "give the model's name"
		if te := (*json.UnmarshalTypeError)(nil); errors.As(err, &te) && te.Field != "" {
			msg = fmt.Sprintf("the field %q cannot be a %s", te.Field, te.Value)
		}
		writeJSON(w, 400, map[string]string{"error": msg})
		return
	}
	c.mu.Lock()
	m := c.models[req.Name]
	n := c.nodes[id]
	online := c.peekLiveLocked(id).conn != nil
	loadable, picture := c.canLoadOnLocked(m, id), m != nil && m.kind() == kindPicture
	busy := c.setupHoldsLocked(id)
	gpuN := 0
	if n != nil && n.Hello != nil {
		gpuN = len(discreteGPUs(n.Hello.GPUs))
	}
	c.mu.Unlock()
	switch {
	case picture:
		writeJSON(w, 409, map[string]string{"error": "that model makes pictures or video: use it under New image"})
		return
	case !loadable:
		writeJSON(w, 409, map[string]string{"error": "that model is not ready in the library yet: check its download on the Models page"})
		return
	case n == nil || !online:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	case busy:
		writeJSON(w, 409, map[string]string{"error": "this node is already setting up a model: wait until it has finished, then try again"})
		return
	case c.attached(id):
		writeJSON(w, 409, map[string]string{"error": attachedNodeMsg})
		return
	}
	if len(req.Pool) > 0 && !c.poolingOn() {
		writeJSON(w, 409, map[string]string{"error": "memory pooling is off: turn it on under Settings → Models first (trusted networks only)"})
		return
	}
	hf := m.Format == modelFormatHF
	if hf { // served by vLLM: llama.cpp's options do not apply (controller_vllm.go)
		if len(req.Pool) > 0 {
			writeJSON(w, 400, map[string]string{"error": "vLLM models cannot use memory pooling: load it on one node, or pick a GGUF model"})
			return
		}
		if err := c.vllmLoadCheck(id, m); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		if m.MaxCtx > 0 && req.Ctx > m.MaxCtx { // vLLM refuses to start past the model's own limit, minutes into the load
			req.Ctx = m.MaxCtx
		}
		req.Parallel = 0 // vLLM batches requests by itself; llama.cpp's slot count would only limit it
		req.GPULayers, req.Threads, req.ExtraArgs, req.CacheType, req.FlashAttn, req.Draft, req.CPUMoe, req.SplitMode = "", 0, nil, "", "", "", "", ""
	}
	if err := c.checkPool(id, req.Pool); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	if req.Ctx <= 0 {
		req.Ctx = m.Ctx
	}
	if err := c.checkServing(&req.CacheType, &req.FlashAttn, req.Draft, req.Name, &req.Parallel); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if !validCPUMoe(req.CPUMoe) {
		writeJSON(w, 400, map[string]string{"error": "experts in RAM must be off, all, or a number of layers"})
		return
	}
	if !validSplitMode(&req.SplitMode) {
		writeJSON(w, 400, map[string]string{"error": "split across GPUs must be by layers or tensor"})
		return
	}
	if req.SplitMode == "tensor" {
		switch {
		case len(req.Pool) > 0:
			writeJSON(w, 400, map[string]string{"error": "a tensor split works between GPUs in one machine, not with a pool: choose layers, or remove the helpers"})
			return
		case req.CacheType != "" || req.FlashAttn == "off":
			writeJSON(w, 400, map[string]string{"error": "a tensor split needs flash attention and the 16-bit context cache"})
			return
		case gpuN < 2:
			writeJSON(w, 400, map[string]string{"error": "this node has fewer than two GPUs, so there is nothing to split across"})
			return
		case c.tooOld(id, sinceSplitMode):
			writeJSON(w, 409, map[string]string{"error": "this node runs an older Outpost that cannot do a tensor split: update it on the Nodes page first, or choose layers"})
			return
		}
	}
	ml := ModelLoad{Name: req.Name, Ctx: req.Ctx, GPULayers: req.GPULayers, Threads: req.Threads, ExtraArgs: req.ExtraArgs, CPUMoe: req.CPUMoe,
		CacheType: req.CacheType, FlashAttn: req.FlashAttn, Draft: req.Draft, Parallel: req.Parallel, SplitMode: req.SplitMode}
	if hf {
		ml.Engine = engineVLLM
	}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), byHandKey{}, true))
	p := newPipeline(cancel)
	p.byHand = true
	// The checks above ran in separate locked sections; claim the node in one section that
	// checks again, so two requests (or a request and the pool keeper) cannot both pass.
	if loadClaimHook != nil {
		loadClaimHook() // tests: something else claims the node or a helper right here
	}
	settled := c.settledBuilds()
	c.mu.Lock()
	var refused string
	switch {
	case !c.canLoadOnLocked(c.models[req.Name], id):
		refused = "that model is not ready in the library yet: check its download on the Models page"
	case c.nodes[id] == nil || c.peekLiveLocked(id).conn == nil:
		refused = msgNodeOffline
	case c.setupHoldsLocked(id):
		refused = "this node is already setting up a model: wait until it has finished, then try again"
	case len(req.Pool) > 0 && !c.poolingOnLocked():
		refused = "memory pooling is off: turn it on under Settings → Models first (trusted networks only)"
	default:
		if err := c.checkPoolLocked(id, req.Pool); err != nil {
			refused = err.Error()
		}
	}
	if refused != "" {
		c.mu.Unlock()
		cancel()
		writeJSON(w, 409, map[string]string{"error": refused})
		return
	}
	n = c.nodes[id]
	retry := c.pipelines[id] // the pool keeper's, or none: a person's load wins over it
	if retry != nil {
		retry.cancel()
	}
	c.pipelines[id] = p
	c.handLocked(id) // a load that was planned for this node before, and has not begun, gives up (place_rules.go)
	c.liftUndoLocked(id, req.Name)
	oldPool := c.poolBeginsLocked(id, req.Pool) // this load starts the pool as its nodes are now (pool_rules.go)
	before := n.LoadPrefs
	// A chat's load that this one takes over, and that never reached the node, had saved over the loan already.
	if (before == nil || before.Loan == nil) && retry != nil && retry.gives && !retry.told {
		before = retry.before
	}
	if len(oldPool) > 0 {
		before = nil // the pool has been taken apart for this load: there is nothing to give back
	}
	written := &ml
	p.before = before // should an Unload end this load and then not reach the node (unloadNotSentLocked)
	n.LoadPrefs, n.LoadDue = written, ""
	if len(req.Pool) == 0 {
		n.LoadDue = ml.Name
	}
	was := c.poolGaveLocked(id, settled, false)
	c.saveNodesLocked()
	c.mu.Unlock()
	c.endRetry(id, retry, ml.Name, ml.Draft)
	c.releaseHelpers(oldPool, req.Pool)
	go func() {
		defer c.endPipeline(id, p)
		err := c.loadPipeline(ctx, id, ml)
		c.giveBackLoan(id, p, before, written, err) // before the failure below is noted: it looks at the node's own report
		if ctx.Err() != nil {
			return // cancelled: an unload or another load has the settings now, or the download was paused
		}
		again := c.poolTried(id, was, err)
		if err != nil {
			log.Printf("node %s: load %s failed: %v", id, ml.Name, explainErr(err))
			c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "failed", Error: c.withBuildHint(id, ml.Name, err) + again})
			if len(req.Pool) > 0 {
				c.loadBackAfterTry(ctx, id) // as after the pool keeper's own try: the node is not left without the model it ran
			}
		}
	}()
	c.nodesSavedNow()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// releaseAfterFailedLoad stops the helpers of a pooled load that failed. A cancelled setup is stopped by
// whoever cancelled it, and a load that worked keeps its helpers.
func (c *Controller) releaseAfterFailedLoad(ctx context.Context, pool []string, err error) {
	if err != nil && ctx.Err() == nil {
		c.releaseHelpers(pool, nil)
	}
}

func (c *Controller) loadPipeline(ctx context.Context, id string, ml ModelLoad) error {
	ml.Loan = nil // the controller's own note (task_loans.go): a node keeps what it is sent, and nothing of a task may stay there
	pr := &poolRun{}
	defer func() {
		if pr.done != nil {
			pr.done() // only now: until the outcome is noted, no other pool may take the build
		}
	}()
	err := c.loadPipelineOn(ctx, id, ml, pr)
	if err != nil {
		return c.poolGoesBack(ctx, id, ml, pr, err)
	}
	return nil
}

// runtimeCtxFor is ctx for the install of llama.cpp for a model: one that needs a special build gets the newest release,
// not the settled one. One that needs a certain build or newer gets the newest when the settled one is older.
func (c *Controller) runtimeCtxFor(ctx context.Context, model string) context.Context {
	c.mu.Lock()
	need := c.llamaNeedLocked(model).top()
	c.mu.Unlock()
	if need > 0 {
		ctx = wantAtLeastBuild(ctx, need)
	}
	if ce := catalogEntry(model); ce != nil && ce.NeedsBuild != "" {
		return wantNewestBuild(ctx)
	}
	return ctx
}

// loadPipelineOn is one try of loadPipeline. pr carries what a pool needs to know about its llama.cpp build (pool_newbuild.go).
func (c *Controller) loadPipelineOn(ctx context.Context, id string, ml ModelLoad, pr *poolRun) (err error) {
	c.mu.Lock()
	n := c.nodes[id]
	m := c.models[ml.Name]
	nc := c.peekLiveLocked(id).conn
	attached := c.attachedLocked(id)
	c.mu.Unlock()
	if attached {
		return errors.New(attachedNodeMsg)
	}
	if n == nil || nc == nil || m == nil {
		return errors.New("the node is not connected, or the model is no longer in the library")
	}
	if m.Format == modelFormatHF { // a Hugging Face folder model: vLLM, not llama.cpp (controller_vllm.go)
		return c.loadVLLMPipeline(ctx, id, m, ml)
	}
	c.mu.Lock()
	pool := append([]string(nil), n.Pool...)
	c.mu.Unlock()
	if err := c.buildRefusal(ctx, id, ml.Name, pool...); err != nil {
		return err // before anything is downloaded
	}
	// 1. llama.cpp (one build across a pool, so the RPC protocol matches)
	c.mu.Lock()
	pool = append([]string(nil), n.Pool...) // read again: the look at the releases takes a while, and an unload ends a pool
	if len(pool) > 0 && !n.PoolDue {
		n.PoolDue = true
		c.saveNodesSoonLocked()
	}
	c.mu.Unlock()
	if len(pool) > 0 {
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("loadPipeline", p)()
				if err == nil { // the clean-up below reads err, and a fault is not a success
					err = errInternal
				}
			}
			c.poolLoaded(id, pool, err)
			if err == nil && !pr.once {
				c.notePoolBuild(id, pr.build)
			}
		}()
	}
	build := pr.force
	if len(pool) > 0 && build == "" {
		var err error
		members := append([]string{id}, pool...)
		if build, err = c.poolBuild(ctx, members); err != nil {
			return err
		}
		pr.need = c.poolNeed(ml.Name)
		if build, err = c.poolBuildFor(ctx, members, ml.Name, build, pr.need); err != nil {
			return err
		}
		if here := c.poolBuildHere(ctx, members, build); here != build {
			// Offline: what all members run, unless the model cannot load on it.
			if n, ok := llamaNumber(here); !ok || n >= pr.need.load {
				build = here
			}
		}
		build = c.poolBuildNow(ctx, id, members, build, pr)
	}
	pr.build, pr.stage = build, "install"
	c.setFreshBuild(id, nil)
	if err := c.installRuntimeOn(c.runtimeCtxFor(ctx, ml.Name), id, build); err != nil {
		return err
	}
	fresh := c.takeFreshBuild(id) // set when this load switched the node to another llama.cpp build
	// 1b. helpers lend their memory
	if len(pool) > 0 {
		if !c.poolingOn() {
			return errors.New("memory pooling is off: turn it on under Settings → Models first")
		}
		// From here helpers may be lending: when the load fails, stop them (the pool keeper
		// starts them again on its next try) instead of leaving them lending until an unload.
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("loadPipeline", p)()
				if err == nil { // the clean-up below reads err, and a fault is not a success
					err = errInternal
				}
			}
			c.releaseAfterFailedLoad(ctx, pool, err)
		}()
		pr.stage = "helpers"
		endpoints, peers, err := c.startHelpers(ctx, id, pool, build)
		if err != nil {
			return err
		}
		ml.RPC, ml.RPCPeers = endpoints, peers
	}
	pr.stage = "files"
	// 2. model files (and the draft model's, for speculative decoding)
	if err := c.dropOtherCopy(ctx, id, m); err != nil {
		return err
	}
	if err := c.ensureModelOnNode(ctx, id, m); err != nil {
		return err
	}
	if ml.Draft != "" {
		c.mu.Lock()
		dm := c.models[ml.Draft]
		ok := c.canLoadOnLocked(dm, id)
		c.mu.Unlock()
		if !ok {
			return fmt.Errorf("the draft model %s is not ready in the library: check its download on the Models page, or load without it", ml.Draft)
		}
		if err := c.dropOtherCopy(ctx, id, dm); err != nil {
			return fmt.Errorf("draft model: %w", err)
		}
		if err := c.ensureModelOnNode(ctx, id, dm); err != nil {
			return fmt.Errorf("draft model: %w", err)
		}
	}
	// 3. load
	if err := ctx.Err(); err != nil {
		return err
	}
	if nc, err = c.nodeConnSoon(ctx, id); err != nil { // the copy may have outlasted a connection
		return err
	}
	pr.stage = "load"
	ml = c.loadForNode(id, ml)
	c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "loading"})
	c.loanSent(id)
	if err := nc.send("model.load", ml); err != nil {
		return err
	}
	loadErr := c.waitNodeOp(ctx, id, "model.load", ml.Name, c.loadWait(ml))
	loadErr = c.loadPastAnswers(ctx, id, ml, loadErr)
	if loadErr == nil {
		if w := c.watchNewBuild(id, ml, fresh); w != nil && fresh != nil {
			if crash := c.firstAnswer(ctx, id, w); crash != "" && ctx.Err() == nil {
				if c.rollBackRuntime(ctx, id, ml, fresh, crash, true) {
					return nil
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return c.loadAgain(ctx, id, ml) // it did load on this build, which may still answer other questions
			}
			if errors.Is(ctx.Err(), context.Canceled) {
				return ctx.Err() // unloaded meanwhile. After a caller's time limit the model is there all the same
			}
		}
	}
	if loadErr == nil && len(pool) == 0 {
		go c.proveTrial(id) // when this node is trying a newer llama.cpp build, one short call proves it
	}
	if loadErr != nil && fresh != nil && len(pool) == 0 && ctx.Err() == nil && loadBuildFault(loadErr) {
		if c.rollBackRuntime(ctx, id, ml, fresh, loadErr.Error(), false) {
			return nil
		}
	}
	return loadErr
}

// rollBackRuntime handles a model that would not load on a llama.cpp build the node got just
// for this load: the node goes back to the build it had, the new one is not tried again there
// for an hour, and the load is repeated once. When that fails too, the model (not the build)
// is the likely cause, so the node returns to the new build and the first error stands.
// crashed: the model did load, and its server crashed over one of its first answers (newbuild.go).
func (c *Controller) rollBackRuntime(ctx context.Context, id string, ml ModelLoad, f *freshBuild, why string, crashed bool) bool {
	label := c.nodeLabel(id)
	c.mu.Lock()
	c.peekLiveLocked(id).newBuild = nil
	c.mu.Unlock()
	did := "did not load " + ml.Name
	if crashed {
		did = "crashed while " + ml.Name + " was answering"
	}
	log.Printf("%s: llama.cpp %s %s (%s); going back to %s", label, f.build, did, why, f.prev)
	c.setRuntimeBlocked(id, f.variant, f.build, fmt.Sprintf("llama.cpp %s %s on %s, so the node went back to %s", f.build, did, label, f.prev))
	if trial := c.settledTrialOf(id, f.variant); trial == "" || trial == f.build { // not a later trial that this node has not installed yet
		c.settledFailNode(id, f.variant, f.build, fmt.Sprintf("it %s on %s", did, label))
	}
	if err := c.installRuntimeTry(ctx, id, f.prev); err != nil {
		log.Printf("%s: could not go back to llama.cpp %s: %v", label, f.prev, explainErr(err))
		return false
	}
	c.takeFreshBuild(id) // going back is not a fresh build
	if ctx.Err() != nil {
		return false
	}
	if err := c.loadAgain(ctx, id, ml); err == nil {
		log.Printf("%s: %s loaded on llama.cpp %s; %s stays blocked on this node for an hour", label, ml.Name, f.prev, f.build)
		go c.deliverNotification("update_failed", "llama.cpp went back to "+f.prev, fmt.Sprintf("llama.cpp %s %s on %s, so the node went back to %s. The newer build is not tried again on this node for an hour.", f.build, did, label, f.prev), "")
		return true
	} else if ctx.Err() != nil {
		return false
	}
	// The older build did not help either: put the newer one back and report the first error.
	c.clearRuntimeBlocked(id, f.variant, f.build)
	if err := c.installRuntimeTry(ctx, id, f.build); err != nil {
		log.Printf("%s: could not return to llama.cpp %s: %v", label, f.build, explainErr(err))
	}
	c.takeFreshBuild(id)
	return false
}

// loadAgain sends a model to its node once more, after a change of llama.cpp there, and waits for it.
func (c *Controller) loadAgain(ctx context.Context, id string, ml ModelLoad) error {
	return c.loadPastAnswers(ctx, id, ml, c.loadOnce(ctx, id, ml))
}

// loadOnce is one message of loadAgain and its outcome.
func (c *Controller) loadOnce(ctx context.Context, id string, ml ModelLoad) error {
	nc, err := c.nodeConnSoon(ctx, id)
	if err != nil {
		return err
	}
	c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "loading"})
	c.loanSent(id)
	if err := nc.send("model.load", ml); err != nil {
		return err
	}
	return c.waitNodeOp(ctx, id, "model.load", ml.Name, c.loadWait(ml))
}

// ensureModelOnNode gets a library model's files onto the node: from another
// node first (checked against the controller's hash), else from Hugging Face
// or the controller.
func (c *Controller) ensureModelOnNode(ctx context.Context, id string, m *ModelRec) error {
	// Before anything is copied anywhere: two files whose names differ only in capitalisation would
	// overwrite each other on a case-insensitive filesystem (macOS, Windows), so the model is refused
	// here rather than after the files have already landed on the node.
	if m != nil {
		var names []string
		for _, f := range m.Files {
			names = append(names, f.Path)
		}
		if collide, msg := hasCaseCollision(names); collide {
			return fmt.Errorf("%s", msg)
		}
	}
	// 2. model files: from another node first, checked against the controller's hash
	if !c.nodeHasModel(id, m.Name) {
		if err := c.copyFromPeers(ctx, id, m); err != nil && ctx.Err() == nil {
			log.Printf("node %s: copy of %s from other nodes failed (%v); using the usual route", id, m.Name, explainErr(err))
		}
	}
	if !c.nodeHasModel(id, m.Name) && m.Storage == "direct" && m.Repo == "" {
		return fmt.Errorf("%s was found on another node and could not be copied from it; it has no download address: bring that node online, or upload the file under Add a model", m.Name)
	}
	if !c.nodeHasModel(id, m.Name) && m.Storage == "direct" {
		base := c.modelBase()
		files := make([]ModelFetchFile, len(m.Files))
		for i, f := range m.Files {
			files[i] = ModelFetchFile{ModelFile: f, URL: hfURLAt(base, m.Repo, m.HFFiles[i])}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		nc, err := c.nodeConnSoon(ctx, id)
		if err != nil {
			return err
		}
		c.setNodeOp(id, OpStatus{Op: "model.fetch", Target: m.Name, State: "downloading", BytesTotal: totalBytes(m.Files)})
		if err := nc.send("model.fetch", ModelFetch{Name: m.Name, Files: files, Base: base, Token: c.hfTokenForNode(ctx, base, files), Reclaim: c.reclaimFor(id, m.Name)}); err != nil {
			return err
		}
		if err := c.waitNodeOp(ctx, id, "model.fetch", m.Name, 24*time.Hour); err != nil {
			return fmt.Errorf("downloading the model on the node: %w", err)
		}
	}
	if !c.nodeHasModel(id, m.Name) && m.Storage != "direct" {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.Lock()
		off, share := m.Offline, m.Share
		c.mu.Unlock()
		if off {
			return fmt.Errorf("%s is kept in the network folder %s, which is not responding; check that the share is mounted on the controller", m.Name, c.shareName(share))
		}
		nc, err := c.nodeConnSoon(ctx, id)
		if err != nil {
			return err
		}
		c.setNodeOp(id, OpStatus{Op: "model.push", Target: m.Name, State: "downloading", BytesTotal: totalBytes(m.Files)})
		if err := nc.send("model.push", ModelPush{Name: m.Name, Files: m.Files, Reclaim: c.reclaimFor(id, m.Name)}); err != nil {
			return err
		}
		if err := c.waitNodeOp(ctx, id, "model.push", m.Name, 24*time.Hour); err != nil {
			return fmt.Errorf("copying the model: %w", err)
		}
		c.freeControllerCopy(id, m.Name)
	}
	return nil
}

// freeControllerCopy drops the controller's stored copy of a model once a node reports holding it, unless
// Settings → Models says to keep copies or Local-only mode is on. The node becomes the seed (other nodes copy from it over the LAN) and
// the model stays in the library as a download from Hugging Face. Only a model with a Hugging Face source is
// ever stored on the controller, so nothing is lost that cannot be fetched again.
func (c *Controller) freeControllerCopy(nodeID, name string) {
	c.mu.Lock()
	keep := c.settings.KeepModelCopies || c.settings.LocalOnly // Local-only mode: a freed copy could not be downloaded again
	m := c.models[name]
	stored := m != nil && m.Storage != "direct" && m.Status == "ready" && m.Repo != "" && m.Share == "" // a network folder is the library: kept
	for id, lv := range c.lives {                                                                       // another node is still being sent this model from the controller's files
		op := lv.op
		if op == nil {
			continue
		}
		if id != nodeID && (op.Op == "model.push" || op.Op == "model.load") && op.Target == name && op.State != "ready" && op.State != "done" && op.State != "failed" {
			stored = false
		}
	}
	if _, rel := c.releasing[name]; rel || c.modelServes[name] > 0 { // a file still streaming, or a release that frees it itself (model_release_guard.go)
		stored = false
	}
	c.mu.Unlock()
	if keep || !stored || !c.nodeHolds(nodeID, m) {
		return
	}
	if err := c.unstoreModel(name, nil); err != nil {
		log.Printf("the controller's copy of %s could not be removed and still takes disk space: %v", name, explainErr(err))
		return
	}
	log.Printf("freed the controller's copy of %s: node %s holds it now", name, c.nodeLabel(nodeID))
}

func totalBytes(fs []ModelFile) int64 {
	var t int64
	for _, f := range fs {
		t += f.Bytes
	}
	return t
}

func (c *Controller) sendToNode(w http.ResponseWriter, id, typ string, body any) {
	answerSent(w, c.tellNode(id, typ, body))
}

// tellNode sends a message to a node, or says why it could not.
func (c *Controller) tellNode(id, typ string, body any) error {
	if nc := c.connOf(id); nc != nil {
		return nc.send(typ, body)
	}
	return errors.New(msgNodeOffline)
}

// answerSent is the answer to a request that only sends a message to a node.
func answerSent(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		writeJSON(w, 200, map[string]bool{"ok": true})
	case err.Error() == msgNodeOffline:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
	default:
		writeJSON(w, 502, map[string]string{"error": err.Error()})
	}
}

func (c *Controller) handleUnloadModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if c.attached(id) {
		writeJSON(w, 409, map[string]string{"error": attachedNodeMsg})
		return
	}
	was := &unloadedNode{}
	c.mu.Lock()
	n := c.nodes[id]
	if n == nil || c.peekLiveLocked(id).conn == nil {
		// Before anything changes: the node keeps its model, so its saved settings, a task's loan in them and its pool must
		// stay too. Without the loan it would run the task's model for good once it is back.
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	}
	if c.peekLiveLocked(id).unloading != nil { // a second click while the first hangs on a dead link
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this node is already being told to unload its model: wait a moment, then try again if the model is still there"})
		return
	}
	p := c.pipelines[id]
	if p != nil && p.release {
		p = nil // a copy to this node that has nothing to do with the model it runs
	}
	if p != nil {
		p.cancel() // stop a setup still in progress
	}
	c.handLocked(id)
	// What runs there and what is on its way: an "Always ready" role would load it again at its next look.
	lv := c.liveLocked(id)
	var off []string
	if lv.hb != nil {
		off = append(off, lv.hb.LoadedModel)
	}
	if lv.placing != nil {
		off = append(off, lv.placing.model)
	}
	if p != nil && n.LoadPrefs != nil {
		off = append(off, n.LoadPrefs.Name)
	}
	for _, m := range off {
		if m != "" && !lv.turnedDown[m].undone {
			c.noteUndoneLocked(id, m)
			was.noted = append(was.noted, m)
		}
	}
	was.hand, was.setup, was.prefs, was.due = lv.hand, p, n.LoadPrefs, n.LoadDue
	was.poolDue, was.poolGave = n.PoolDue, n.PoolGave
	n.LoadPrefs, n.LoadDue = nil, ""
	was.pool = c.poolEndsLocked(id)
	lv.unloading = was
	c.saveNodesLocked()
	c.mu.Unlock()
	waitPipeline(p, 5*time.Second) // the setup may be mid-send: our stop must come after its last message
	c.nodesSavedNow()
	err := c.tellNode(id, "model.unload", struct{}{})
	c.endUnload(id, was, err == nil)
	answerSent(w, err)
}

// unloadedNode is what an Unload changed in a node's record, to put back when the node could not be told.
type unloadedNode struct {
	hand     int       // the count of a person's changes, this one included
	setup    *pipeline // the setup it ended, or nil
	prefs    *ModelLoad
	due      string
	pool     []string
	poolDue  bool
	poolGave *poolGave
	noted    []string // the models noted as taken off by a person
}

func (u *unloadedNode) helpers() []string {
	if u == nil {
		return nil
	}
	return u.pool
}

// endUnload ends what an Unload began: the pool's helpers are free, or, when the node was not told, all is as it was.
func (c *Controller) endUnload(id string, was *unloadedNode, told bool) {
	c.mu.Lock()
	if lv := c.lives[id]; lv != nil { // not of a node that was removed meanwhile
		lv.unloading = nil
	}
	var ln *TaskLoan
	if !told {
		ln = c.unloadNotSentLocked(id, was)
		c.saveNodesLocked()
	}
	var keep []string // in the pool that stands again, or in one that was begun since
	for _, h := range was.pool {
		if c.lendingToLocked(h) != "" {
			keep = append(keep, h)
		}
	}
	c.mu.Unlock()
	c.releaseHelpers(was.pool, keep)
	if !told {
		c.nodesSavedNow()
	}
	if ln != nil {
		c.loanStandsAgain(id, ln)
	}
}

// unloadNotSentLocked puts back what an Unload changed, because the connection to the node ended before the node was
// told: the model stays where it is, so nothing was taken off. Whoever has changed the node since wins. It returns the
// task's loan that stands again, if there was one. c.mu must be held.
func (c *Controller) unloadNotSentLocked(id string, was *unloadedNode) *TaskLoan {
	for _, m := range was.noted {
		c.liftUndoLocked(id, m)
	}
	n, p := c.nodes[id], c.pipelines[id]
	if p != nil && p.release {
		p = nil // only a copy to the node, as in handleUnloadModel
	}
	if n == nil || c.peekLiveLocked(id).hand != was.hand || n.LoadPrefs != nil || len(n.Pool) > 0 || p != nil && p != was.setup {
		return nil
	}
	switch s := was.setup; {
	case s != nil && !s.told && s.before != nil: // the node never heard of that load: it runs what it ran before
		n.LoadPrefs = s.before
	case slices.ContainsFunc(was.pool, func(h string) bool {
		hn := c.nodes[h]
		return hn == nil || hn.LoadPrefs != nil || c.lendingToLocked(h) != ""
	}):
		return nil // a helper has been given something else to do
	default:
		n.LoadPrefs, n.Pool, n.PoolDue, n.PoolGave = was.prefs, was.pool, was.poolDue, was.poolGave
		if was.setup == nil {
			n.LoadDue = was.due
		}
	}
	if n.LoadPrefs == nil || n.LoadPrefs.Loan == nil {
		return nil
	}
	ln := *n.LoadPrefs.Loan
	return &ln
}

// handlePauseNodeDownload stops the model download a node is doing for a load: the setup on the controller
// ends and the node keeps the partial files. Loading the model again (Resume) continues from them.
func (c *Controller) handlePauseNodeDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if c.tooOld(id, sinceFetchStop) { // it would ignore the stop and finish the download
		writeJSON(w, 409, map[string]string{"error": "this node runs an older Outpost that cannot pause a download: let it finish, or update the node on the Nodes page first"})
		return
	}
	c.mu.Lock()
	if c.peekLiveLocked(id).conn == nil { // it goes on with the download when it is back: the setup that waits for it must too
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	}
	op := c.peekLiveLocked(id).op
	var target string
	if op != nil && op.Op == "model.fetch" && op.State == "downloading" {
		target = op.Target
	}
	p := c.pipelines[id]
	if target != "" && p != nil {
		p.cancel()
	}
	c.mu.Unlock()
	if target == "" {
		writeJSON(w, 409, map[string]string{"error": "this node is not downloading a model, so there is nothing to stop"})
		return
	}
	waitPipeline(p, 5*time.Second)
	c.sendToNode(w, id, "model.fetch.stop", ModelFetchStop{Name: target})
}

func (c *Controller) handleRemoveNodeModel(w http.ResponseWriter, r *http.Request) {
	c.endPoolOfDeleted(r.PathValue("id"), []string{r.PathValue("name")})
	c.sendToNode(w, r.PathValue("id"), "model.remove", ModelRemove{Name: r.PathValue("name")})
}

// handleCleanupNodeModels deletes several stored models from one node's disk.
// The node decides what is in use and keeps those.
func (c *Controller) handleCleanupNodeModels(w http.ResponseWriter, r *http.Request) {
	var req ModelCleanup
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || (len(req.Names) == 0 && !req.Incomplete) {
		writeJSON(w, 400, map[string]string{"error": "nothing is selected: select at least one item"})
		return
	}
	c.endPoolOfDeleted(r.PathValue("id"), req.Names)
	c.sendToNode(w, r.PathValue("id"), "model.cleanup", req)
}

// withBuildHint adds to a failed load's message what a special-build model needs and the llama.cpp
// build the node runs, since a stock build that is too old is the likely cause. Other models get the
// plain error.
func (c *Controller) withBuildHint(id, model string, err error) string {
	ce := catalogEntry(model)
	if ce == nil || ce.NeedsBuild == "" {
		return explainErr(err)
	}
	have := "an unknown llama.cpp build"
	c.mu.Lock()
	if n := c.nodes[id]; n != nil && n.Hello != nil && n.Hello.Runtime != nil {
		have = "llama.cpp " + n.Hello.Runtime.Build
	}
	c.mu.Unlock()
	return fmt.Sprintf("%v. This model is marked as needing a special llama.cpp build (%s), and the node runs %s. Outpost installs the newest official release for such models, so if that one is too old the model cannot load until llama.cpp supports it.", err, ce.NeedsBuild, have)
}

// opEventText is the short line for a failed node operation in the node's history.
func opEventText(st OpStatus) string {
	switch st.Op {
	case "model.load":
		return "Loading " + st.Target + " failed"
	case "runtime":
		return "Installing llama.cpp failed"
	case "model.push":
		return "Copying " + st.Target + " failed"
	}
	return "Getting " + st.Target + " failed"
}
