package main

// Models by name on the outside APIs (OpenAI, Responses, Anthropic, Ollama):
// which names a client may ask for (apiModels), and loading a library model no
// node has loaded when a request names it (ensureModelReady).
//
// Loading follows the hands-off placement rules (placement.go): Automatic mode
// only, on an idle node whose Model control is Automatic, within the download
// limit. Requests for the same model share one load, and the load goes on when
// a client gives up, so its next try finds the model instead of starting over.
// A second copy of a model whose nodes stay busy is started by api_copies.go.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"
)

// apiModel is one name a client can put in "model".
type apiModel struct {
	ID     string
	Label  string // empty when the library does not know the model
	Loaded bool   // ready on a node now ("auto": some model that Auto may use is)
	Vision bool
	Ctx    int // the context a request would get it loaded with; 0 when loaded or not known
	Bytes  int64
	Added  time.Time
}

// apiModels lists "auto", then by name the chat models that are loaded and
// those a request can get loaded.
func (c *Controller) apiModels() []apiModel {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	// Not workerNodes: a model on a node that is taking no work for a moment (a picture is rendering) is still loaded.
	loaded, names := map[string]bool{}, map[string]bool{}
	for id, n := range c.nodes {
		if hb := c.peekLiveLocked(id).hb; c.peekLiveLocked(id).conn != nil && hb != nil && hb.InferenceRdy && !hb.Paused && hb.LoadedModel != "" && !c.setupTakesModelLocked(id) && n.Hours.open(now) {
			loaded[hb.LoadedModel], names[hb.LoadedModel] = true, true
		}
	}
	for name := range c.models {
		if !names[name] && (c.modelServedLocked(name, now) || c.modelExpectedLocked(name, now) || c.apiLoadableLocked(name)) {
			names[name] = true
		}
	}
	out := []apiModel{}
	for name := range names {
		am := apiModel{ID: name, Loaded: loaded[name]}
		if m := c.models[name]; m != nil {
			am.Label, am.Vision, am.Bytes, am.Added = m.Label, m.hasVision(), m.BytesTotal, m.Added
			if !am.Loaded {
				am.Ctx = c.unloadedCtxLocked(name)
			}
		}
		out = append(out, am)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return append([]apiModel{{ID: "auto", Loaded: c.autoReadyLocked(loaded)}}, out...)
}

// unloadedCtxLocked is the context a model that no node has ready now comes back with: what a node's own saved
// load says, for a node that is asleep, restarting or lending its place to another model, and else the library's.
// c.mu must be held.
func (c *Controller) unloadedCtxLocked(model string) int {
	own, now := 0, time.Now()
	for id, n := range c.nodes {
		if lp := n.LoadPrefs; lp != nil && lp.Name == model && lp.Loan == nil && (c.asleepLocked(id) || c.notHeardYetLocked(id, now)) {
			own = max(own, lp.Ctx)
		} else if lp != nil && lp.Loan != nil && lp.Loan.Prev != nil && lp.Loan.Prev.Name == model {
			own = max(own, lp.Loan.Prev.Ctx)
		}
	}
	if own == 0 {
		own = c.models[model].Ctx
	}
	return own
}

// apiLoadableLocked reports whether a request naming this library model could
// get it loaded once a node is free: what a model picker should offer. Whether
// a node is busy or short of disk space right now is not looked at. c.mu must be held.
func (c *Controller) apiLoadableLocked(name string) bool {
	m := c.models[name]
	if placementMode(c.settings) != placeAuto || m == nil || m.Status != "ready" && !m.filesKnown() || notChatModel(m) || m.Format != "" || m.manualOnly() {
		return false
	}
	limit := placementAutoBytes(c.settings)
	need := needOf(m.Name, m.BytesTotal, m.Ctx, pickShape(m.Shape, c.catShapes[m.Name]))
	helpers := c.helperNodesLocked()
	for id, n := range c.nodes {
		if !c.apiMayLoadOnLocked(id, n, helpers) || !c.canLoadOnLocked(m, id) || c.otherCopyLocked(id, m) {
			continue
		}
		vram, ram, buildOK := n.loadableMemory()
		if !buildOK || n.fitFor(need, vram, ram) == fitNo {
			continue
		}
		if m.BytesTotal <= limit || nodeHasModel(n, name) {
			return true
		}
	}
	return false
}

// apiMayLoadOnLocked: the node is online and its settings let a request change
// its model. c.mu must be held.
func (c *Controller) apiMayLoadOnLocked(id string, n *NodeRec, helpers map[string]bool) bool {
	return n.chatSwitchOn() && c.peekLiveLocked(id).conn != nil && n.Hello != nil && c.peekLiveLocked(id).hb != nil &&
		!c.engineLocked(id) && len(n.Pool) == 0 && !helpers[id]
}

func nodeHasModel(n *NodeRec, name string) bool {
	for _, m := range n.Hello.Models {
		if m.Name == name {
			return true
		}
	}
	return false
}

// notChatModel: embedding, speech, reranker and decision models never answer a chat request.
func notChatModel(m *ModelRec) bool {
	return m.kind() != kindChat
}

// modelServedLocked reports whether a node has the model, or has it again
// shortly (restarting, or asleep and woken by a request). An offline or paused
// node does not count: its last heartbeat still names the model, but it cannot
// answer. Nor does a node setting up a model (setupTakesModelLocked): it is leaving this one, or loading
// it, which can take longer than a request waits for a slot (loadingLocked).
// Nor does a node not heard from since the controller started: it may be
// switched off (modelExpectedLocked).
// c.mu must be held.
func (c *Controller) modelServedLocked(model string, now time.Time) bool {
	for id, n := range c.nodes {
		hb := c.peekLiveLocked(id).hb
		if (hb != nil && hb.Paused) || !n.Hours.open(now) || c.setupTakesModelLocked(id) || c.notHeardYetLocked(id, now) {
			continue
		}
		if c.modelComingBackLocked(id, now) == model && (hb == nil || hb.LoadedModel == "" || hb.LoadedModel == model) {
			return true
		}
		if c.peekLiveLocked(id).conn == nil && !c.asleepLocked(id) {
			continue
		}
		if hb != nil && hb.LoadedModel == model {
			return true
		}
		// Asleep since before the controller started: its saved load settings say what it wakes up with.
		if hb == nil && c.asleepLocked(id) && n.LoadPrefs != nil && n.LoadPrefs.Name == model {
			return true
		}
	}
	return false
}

// modelExpectedLocked: right after a controller start, a node that has not connected yet may bring the model.
// c.mu must be held.
func (c *Controller) modelExpectedLocked(model string, now time.Time) bool {
	for id, n := range c.nodes {
		if c.notHeardYetLocked(id, now) && n.Hours.open(now) && c.modelComingBackLocked(id, now) == model {
			return true
		}
	}
	return false
}

// loadErr is a refusal or failure to load a model, with the HTTP status to answer.
type loadErr struct {
	code int // 404 will not work as things are, 503 worth another try later, 502 the load failed
	msg  string
	err  error // the cause, when a load was tried
	// How long until another try may go better (api_retry.go); 0 when that is not known.
	again time.Duration
}

func (e *loadErr) Error() string { return e.msg }
func (e *loadErr) Unwrap() error { return e.err }

func loadErrCode(err error) int {
	var le *loadErr
	if errors.As(err, &le) {
		return le.code
	}
	return http.StatusServiceUnavailable
}

// apiLoad is a load an API request started; requests for the same model wait on it.
type apiLoad struct {
	node string
	done chan struct{} // closed when the load ended, after err is set
	err  error
}

// apiFail is a load that just failed. Clients retry server errors by themselves, and each try would
// take a node through the same long failure, so for apiFailWait they get the same answer at once.
type apiFail struct {
	err   error
	until time.Time
}

var apiFailWait = 2 * time.Minute // a variable so that tests need not wait

// apiMayRemove: may this request remove models from a node's disk to make room? As in chat, only an admin
// may, signed in or with a full access token: a token limited to the APIs is for tools and does not manage the cluster.
func (c *Controller) apiMayRemove(r *http.Request) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, found := c.liveSessionLocked(r); found {
		if u := c.sessionUserLocked(k); u != nil {
			return u.isAdmin()
		}
	}
	i := c.bearerAPIToken(r)
	return i >= 0 && c.apiTokens[i].Scope == "" && c.tokenUserLocked(&c.apiTokens[i]).isAdmin()
}

// ensureModelReady makes sure a library model named by an API client is loaded
// somewhere, loading it on an idle node in Automatic mode. It returns nil when
// a node has it, or when the library does not know the name (acquiring a node
// then gives the usual "no ready node has it"). mayRemove: the request may
// remove other models from a node's disk to make room (apiMayRemove).
func (c *Controller) ensureModelReady(ctx context.Context, model string, mayRemove bool) error {
	if model == "" {
		return nil
	}
	for {
		c.mu.Lock()
		if c.modelServedLocked(model, time.Now()) {
			c.mu.Unlock()
			return nil
		}
		// The first for nodesBackWait at most, then it is loaded elsewhere; the second as for any load under way (loadingLocked).
		if c.modelExpectedLocked(model, time.Now()) || c.modelStillLoadingLocked(model) {
			c.mu.Unlock()
			select {
			case <-time.After(500 * time.Millisecond):
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if l := c.apiLoads[model]; l != nil {
			c.mu.Unlock()
			return l.wait(ctx)
		}
		if done := c.loadingLocked(model); done != nil { // someone else is loading it: from the web UI, a chat, a task
			c.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if c.models[model] == nil {
			c.mu.Unlock()
			return nil
		}
		if f, ok := c.apiFails[model]; ok && time.Now().Before(f.until) {
			c.mu.Unlock()
			return f.err
		}
		plan, err := c.planNamedModelLocked(model, mayRemove)
		if err != nil {
			c.mu.Unlock()
			return err
		}
		plan.Why = "asked for through the API"
		l := c.startAPILoadLocked(plan, func(err error) {
			delete(c.apiFails, model)
			if err != nil && !noTurn(err) { // a node that was taken away says nothing about the model: the next request plans anew
				if c.apiFails == nil {
					c.apiFails = map[string]apiFail{}
				}
				c.apiFails[model] = apiFail{err, time.Now().Add(apiFailWait)}
			}
		})
		c.mu.Unlock()
		return l.wait(ctx)
	}
}

// startAPILoadLocked runs a planned load in the background and records it in apiLoads, which holds the
// node from now on. ended is called with c.mu held when it is over. c.mu must be held.
func (c *Controller) startAPILoadLocked(plan *chatLoadPlan, ended func(error)) *apiLoad {
	l := &apiLoad{node: plan.Node, done: make(chan struct{})}
	if c.apiLoads == nil {
		c.apiLoads = map[string]*apiLoad{}
	}
	c.apiLoads[plan.Model] = l
	go func() {
		// Not the request's context: a client that gives up on a long load usually asks again.
		if err := c.runChatLoad(context.Background(), plan); err != nil {
			l.err = &loadErr{code: http.StatusBadGateway, msg: fmt.Sprintf("could not load %s on %s: %v", plan.Model, plan.NodeName, err), err: err}
		}
		if l.err != nil {
			c.noteLoadFailed(plan.Node, plan.Model, l.err) // another node comes first next time (betterNamedPlan)
		}
		c.mu.Lock()
		ended(l.err)
		delete(c.apiLoads, plan.Model)
		c.mu.Unlock()
		close(l.done)
	}()
	return l
}

func (l *apiLoad) wait(ctx context.Context) error {
	select {
	case <-l.done:
		return l.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// loadingLocked finds a setup already under way for this model; the channel
// closes when it ends. c.mu must be held.
func (c *Controller) loadingLocked(model string) <-chan struct{} {
	for _, lv := range c.lives {
		p := lv.placing
		if p == nil {
			continue
		}
		if p.model == model {
			return p.done
		}
	}
	for id, p := range c.pipelines {
		if n := c.nodes[id]; p != nil && !p.release && p.done != nil && n != nil && n.LoadPrefs != nil && n.LoadPrefs.Name == model {
			return p.done
		}
	}
	return nil
}

// planNamedModelLocked finds an idle, allowed node that can load a specific
// library model, or says why there is none. c.mu must be held.
func (c *Controller) planNamedModelLocked(model string, mayRemove bool) (*chatLoadPlan, error) {
	var again time.Duration // with a 503: when it may be worth asking again; the soonest of all nodes
	refuse := func(code int, why string) (*chatLoadPlan, error) {
		return nil, &loadErr{code: code, msg: fmt.Sprintf("no ready node has %s loaded, and it could not be loaded now: %s", model, why), again: again}
	}
	soonest := func(d time.Duration) {
		if again == 0 || d < again {
			again = d
		}
	}
	m := c.models[model]
	held := false // a node can load it from its own disk while the controller is still fetching a copy
	for id := range c.nodes {
		held = held || c.canLoadOnLocked(m, id)
	}
	switch {
	case m == nil:
		return refuse(404, "it is not in the library")
	case notChatModel(m):
		return refuse(404, "it is not a chat model")
	case m.Status == "failed" && !held:
		return refuse(404, "adding it to the library failed")
	case m.Status != "ready" && !held:
		soonest(retryMost) // a download, mostly
		return refuse(503, "it is still being added to the library")
	case m.Format != "":
		return refuse(404, "a vLLM model is only loaded by hand, on the Models page")
	case m.manualOnly():
		return refuse(404, manualOnlyWhy+", so only a person loads it, on the Models page")
	case placementMode(c.settings) != placeAuto:
		return refuse(404, "Placement is not set to Automatic (Models, Ready models)")
	}
	limit := placementAutoBytes(c.settings)
	now := time.Now()
	helpers := c.helperNodesLocked()
	var best *chatLoadPlan
	// The reason given is the most hopeful one: a node that only has to become free beats one that never fits.
	why, code := "no online node lets Outpost change its model", 404
	for id, n := range c.nodes {
		if !c.apiMayLoadOnLocked(id, n, helpers) || !c.canLoadOnLocked(m, id) {
			continue
		}
		hb := c.peekLiveLocked(id).hb
		l := c.nodeLookLocked(id, helpers, now) // the rules are in place_rules.go
		lose, soon := l.mayLose(placeSwitch, false)
		p, no := c.planOnNodeFilter(id, n, hb, "", model, true, false)
		if p != nil {
			p.failed = c.failedThereLocked(id, model)
			p.borrow = true // no person chose this node: what it runs comes back afterwards
			p.since = c.peekLiveLocked(p.Node).hand + 1
		}
		switch {
		case p == nil && code == 404:
			why = "it does not fit on a node that may change its model"
			if no == noBuildYet || no == holdsOther {
				why = no
			}
		case p == nil:
		case p.Download && p.Bytes > limit:
			if code == 404 {
				why = fmt.Sprintf("its %s download is over the %s limit for automatic downloads", humanBytes(p.Bytes), humanBytes(limit))
			}
		case len(p.Removals) > 0 && !mayRemove:
			if code == 404 {
				why = "making room for it would remove other models, which only an admin's full access token may do"
			}
		case l.wait() != "":
			why, code = "every node that can run it is busy, paused, outside its working hours or giving its GPU to a game or another program; try again later", 503
			if l.long() {
				soonest(retryMost)
			} else {
				soonest(retryBusy)
			}
		case !lose && soon:
			soonest(max(chatSwitchCool-now.Sub(c.chatSw.switchedAt(id)), time.Second))
			if code == 404 {
				why, code = fmt.Sprintf("the node that can run it changed models less than %d minutes ago; try again later", int(chatSwitchCool/time.Minute)), 503
			}
		case best == nil || betterNamedPlan(p, best):
			best = p
		}
	}
	if best == nil {
		return refuse(code, why)
	}
	return best, nil
}

// betterNamedPlan: a node where the model failed to load comes after the others, the latest failure last; but nothing is
// removed from a disk because a load failed elsewhere. Then on disk before a download, a download before removals, and
// an empty node before one whose model would be replaced.
func betterNamedPlan(a, b *chatLoadPlan) bool {
	if (a.class == 2) == (b.class == 2) && !a.failed.Equal(b.failed) {
		return a.failed.Before(b.failed) // zero: it did not fail there
	}
	if a.class != b.class {
		return a.class < b.class
	}
	if (a.Prev == "") != (b.Prev == "") {
		return a.Prev == ""
	}
	return a.Node < b.Node
}

// apiPreload loads a named model without running anything on it (Ollama's empty
// request). "auto" has nothing to load.
func (c *Controller) apiPreload(ctx context.Context, model string, mayRemove bool) (int, error) {
	model = c.apiModelAlias(model)
	if model == "" || model == "auto" || model == "outpost" {
		return 0, nil
	}
	if err := c.ensureModelReady(ctx, model, mayRemove); err != nil {
		return loadErrCode(err), err
	}
	c.mu.Lock()
	ok := c.modelServedLocked(model, time.Now())
	c.mu.Unlock()
	if !ok {
		return 404, fmt.Errorf("no ready node has %s loaded: load it on the Nodes page, or pick another model", model)
	}
	return 0, nil
}
