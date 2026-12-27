package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Many random orders of what happens around choosing a node and changing its model, run against a controller with
// its real node hub, its real Load and Unload handlers, the real path of an API request (apiAcquire), of a chat on
// Auto (chatSwitch), of a task's models (loadForTask) and the real check that puts models back (loanPass). The nodes
// are the stand-ins of pool_orders_test.go, which here also answer questions. After every few events the cluster is
// left to come to rest, and the rules of docs/placement-rules.md are checked. A failure prints its seed and the events:
//
//	OUTPOST_PLACE_SEED=2003 go test ./cmd/outpost -run TestPlaceOrders
//	OUTPOST_PLACE_ORDERS=300 go test ./cmd/outpost -run TestPlaceOrders -timeout 60m

// placeManual is the node whose Model control is Manual: only a person changes its model.
const placeManual = "e"

type placeWorld struct {
	*orderWorld
	ahead time.Duration // how far the loan check's clock is ahead

	// Guarded by orderWorld.mu, as the stand-in nodes are.
	jobs     map[string]map[string]bool // node -> the questions it is answering
	hand     map[string]bool            // a person changed the node's model since the cluster last rested
	paused   map[string]bool
	pausedAt map[string]time.Time // since when the controller has known that the node is paused
	bad      []string             // rules that were seen broken while things happened

	// Only the test's own goroutine uses these.
	gen       int               // counts controllers
	pending   map[string]string // node -> what a person asked for since the last rest ("-": unload)
	own       map[string]string // node -> the model a person chose there, once the node ran it ("": none)
	handLoads map[string]int    // loads that a person was granted on a node
	tasks     []*Task           // of this controller, still running
	taskN     int

	took int          // how long the last question took, to vary the next; w.mu
	long atomic.Int64 // how long the next questions take, in nanoseconds; 0: a few milliseconds

	reqs sync.WaitGroup
}

func (w *placeWorld) broke(format string, a ...any) { // w.mu held
	w.bad = append(w.bad, fmt.Sprintf(format, a...))
}

// prepare gives a new controller what this test adds to the pool test's: two more models, the roles, a chat.
func (w *placeWorld) prepare() {
	c := w.c
	w.gen++
	c.mu.Lock()
	c.models["v"] = &ModelRec{Name: "v", Status: "ready", Storage: "controller", Files: []ModelFile{{Path: "v.gguf", Bytes: 1000}}, HFFiles: []string{"v.gguf", "mmproj-v.gguf"}, BytesTotal: 1000, Ctx: 4096}
	c.models["big"] = &ModelRec{Name: "big", Status: "ready", Storage: "controller", Files: []ModelFile{{Path: "big.gguf", Bytes: 1 << 50}}, BytesTotal: 1 << 50, Ctx: 4096}
	// Coding is kept ready with x: the role keeper puts it on a node that runs nothing, when no node has it.
	c.settings.Roles = []RoleCfg{{Role: roleGeneral, Keep: "demand"}, {Role: roleCoding, Model: "x", Keep: "always"}, {Role: roleVision, Model: "v", Keep: "demand"}}
	c.tasks = map[string]*Task{}
	c.chats = map[string]*Chat{"c1": {ID: "c1"}}
	off := false
	if n := c.nodes[placeManual]; n != nil {
		n.ChatSwitch, n.TaskModels = &off, &off
	}
	c.saveNodesLocked()
	c.mu.Unlock()
	c.loansAtStart()
	w.tasks = nil
}

func newPlaceWorld(t *testing.T, seed int64) *placeWorld {
	ow := newOrderWorld(t, seed, "a", "b", "c", "d", placeManual)
	w := &placeWorld{orderWorld: ow, jobs: map[string]map[string]bool{}, hand: map[string]bool{}, paused: map[string]bool{}, pausedAt: map[string]time.Time{},
		pending: map[string]string{}, own: map[string]string{}, handLoads: map[string]int{}}
	ow.mu.Lock()
	ow.also = w.message
	ow.hello = func(n *orderNode, h *Hello) {
		h.RAMBytes, h.ModelsFreeBytes, h.MemBWGBs = 64<<30, 1<<40, 60
		h.CPU.Cores = 16
		for id := range w.jobs[n.id] {
			h.RunningJobs = append(h.RunningJobs, id) // its program ran on: it still answers these
		}
	}
	for _, id := range ow.ids {
		n := ow.nodes[id]
		n.disk["v"], n.disk["big"] = true, true
		n.more = func(hb *Heartbeat) { // w.mu held
			hb.Paused, hb.InferenceBusy = w.paused[n.id], len(w.jobs[n.id])
		}
		n.sendLocked("node.hello_update", n.helloLocked())
	}
	ow.mu.Unlock()
	w.prepare()
	t.Cleanup(w.reqs.Wait)
	w.rest()
	return w
}

// message is what a stand-in node does besides, for each message it works on. w.mu is held.
func (w *placeWorld) message(n *orderNode, env Envelope) {
	switch env.Type {
	case "job.dispatch":
		var jd JobDispatch
		if json.Unmarshal(env.Body, &jd) != nil || jd.Kind != "inference" {
			return
		}
		if n.loaded == "" || n.err != "" {
			n.sendLocked("job.result", JobResult{JobID: jd.JobID, Status: "failed", Error: errf("inference_unavailable", true, "no model is loaded")})
			return
		}
		if w.jobs[n.id] == nil {
			w.jobs[n.id] = map[string]bool{}
		}
		w.jobs[n.id][jd.JobID] = true
		if len(w.jobs[n.id]) > 1 {
			w.broke("%s was given %d questions at once, and its model has one slot", n.id, len(w.jobs[n.id]))
		}
		w.took = w.took*31 + 7
		run, model, takes := n.run, n.loaded, time.Duration(1+(w.took&0xffff)%25)*time.Millisecond // not w.rng: that is the test's own, read without a lock
		if d := w.long.Load(); d > 0 {
			takes = time.Duration(d)
		}
		go func() {
			time.Sleep(takes)
			w.mu.Lock()
			defer w.mu.Unlock()
			if !w.jobs[n.id][jd.JobID] {
				return // cancelled, or its model was taken
			}
			delete(w.jobs[n.id], jd.JobID)
			if n.up && n.run == run {
				out, _ := json.Marshal(InferenceOutput{Text: "ok", Model: model, FinishReason: "stop"})
				res := JobResult{JobID: jd.JobID, Status: "succeeded", Output: out}
				if n.conn == nil { // no connection at this moment: the result waits for the next one, as on a node (link.go)
					b, _ := newEnvelope("job.result", res)
					n.mail = append(n.mail, b)
				} else {
					n.sendLocked("job.result", res)
				}
				w.moves.Add(1)
			}
		}()
	case "job.cancel":
		var jc JobCancel
		if json.Unmarshal(env.Body, &jc) == nil {
			delete(w.jobs[n.id], jc.JobID)
		}
	case "model.load", "model.unload", "rpc.start":
		if at := w.pausedAt[n.id]; w.paused[n.id] && !at.IsZero() && time.Since(at) > 300*time.Millisecond && !w.hand[n.id] {
			w.broke("%s is paused and was sent %s, and no person asked for that", n.id, env.Type)
		}
		if len(w.jobs[n.id]) > 0 && !w.hand[n.id] {
			w.broke("%s was sent %s while it answered a question, and no person asked for that", n.id, env.Type)
		}
		for id := range w.jobs[n.id] { // llama-server stops, and its answers with it
			n.sendLocked("job.result", JobResult{JobID: id, Status: "failed", Error: errf("inference_unavailable", true, "the model was stopped")})
		}
		delete(w.jobs, n.id)
	}
}

// ---------- what people and programs do ----------

// ask runs a request on its own goroutine: get runs on the controller and gives the node that will answer.
func (w *placeWorld) ask(what, uid string, get func(ctx context.Context, c *Controller) (node string, release func(), err error)) {
	c := w.c
	w.say("%s by %s", what, uid)
	w.reqs.Add(1)
	go func() {
		defer w.reqs.Done()
		ctx, cancel := context.WithTimeout(asUser(context.Background(), uid), 20*time.Second)
		defer cancel()
		began := time.Now()
		node, release, err := get(ctx, c)
		if err == nil {
			w.mu.Lock()
			if at := w.pausedAt[node]; !at.IsZero() && at.Before(began) && w.paused[node] {
				w.broke("%s was given to the paused node %s", what, node)
			}
			w.mu.Unlock()
			_, err = c.runInferenceJob(ctx, node, InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hello"}}}, "order", 10*time.Second)
			release()
		}
		w.moves.Add(1)
		w.mu.Lock()
		defer w.mu.Unlock()
		switch {
		case err == nil:
			w.story = append(w.story, fmt.Sprintf("    %s by %s: answered by %s", what, uid, node))
		case errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 15*time.Second:
			w.broke("%s waited %s and got no answer and no reason (%v)", what, time.Since(began).Round(time.Second), err)
		case strings.TrimSpace(err.Error()) == "":
			w.broke("%s failed without a message", what)
		default:
			w.story = append(w.story, fmt.Sprintf("    %s by %s: %v", what, uid, err))
		}
	}()
}

func (w *placeWorld) who() string { return []string{"u1", "u2", "u3"}[w.rng.Intn(3)] }

// api is a request on an outside API that names a model ("": any).
func (w *placeWorld) api(model string) {
	w.ask("an API request for "+firstNonEmpty(model, "any model"), w.who(), func(ctx context.Context, c *Controller) (string, func(), error) {
		run, _, err := c.apiAcquire(ctx, model, false)
		if err != nil {
			return "", nil, err
		}
		return run.node, run.release, nil
	})
}

// pinned is a chat that is set to one node.
func (w *placeWorld) pinned(id string) {
	w.ask("a chat set to "+id, w.who(), func(ctx context.Context, c *Controller) (string, func(), error) {
		node, err := c.acquireModelNode(ctx, id, "", 400*time.Millisecond)
		return node, func() { c.releaseNode(node) }, err
	})
}

// picture is a chat on Auto with a picture in it: it needs the vision model, and loads it when no node has it.
func (w *placeWorld) picture() {
	w.ask("a chat on Auto with a picture", adminID, func(ctx context.Context, c *Controller) (string, func(), error) {
		if _, _, abort := c.chatSwitch(ctx, "c1", "auto", pictureHist()); abort != nil {
			return "", nil, errors.New("the chat stopped: " + abort.Error)
		}
		node, err := c.acquireModelNode(ctx, "auto", "", 400*time.Millisecond)
		return node, func() { c.releaseNode(node) }, err
	})
}

// load is a person's Load.
func (w *placeWorld) load(id, model string) {
	b, _ := json.Marshal(map[string]any{"name": model})
	w.mu.Lock()
	w.hand[id] = true // before the request: the load may reach the node before it returns
	w.mu.Unlock()
	code, said := w.requestSaid("POST", "/load", map[string]string{"id": id}, string(b), w.c.handleLoadModel)
	w.say("a person loads %s on %s: %d", model, id, code)
	switch {
	case code == 200:
		w.pending[id] = model
		w.handLoads[id]++
	case strings.Contains(said, "already setting up a model"):
		w.c.mu.Lock()
		p := w.c.pipelines[id]
		own := p != nil && (p.byHand || p.release)
		w.c.mu.Unlock()
		if !own && p != nil {
			w.fail("a person's Load on %s was refused because of a load that no person started: %s", id, said)
		}
	}
}

func (w *placeWorld) unload(id string) {
	w.mu.Lock()
	w.hand[id] = true
	w.mu.Unlock()
	code := w.request("POST", "/unload", map[string]string{"id": id}, "", w.c.handleUnloadModel)
	w.say("a person unloads %s: %d", id, code)
	if code == 200 {
		w.pending[id] = "-"
	} else {
		delete(w.own, id) // the node was not told
	}
}

// task has a task load a model on a node, as a task that picks models does.
func (w *placeWorld) task(id, model string) {
	w.taskN++
	tk := &Task{ID: fmt.Sprintf("task%d-%d", w.gen, w.taskN), Title: "demo", Status: "running", AutoModels: true, dir: w.t.TempDir(), done: make(chan struct{})}
	c := w.c
	c.mu.Lock()
	c.tasks[tk.ID] = tk
	c.mu.Unlock()
	w.tasks = append(w.tasks, tk)
	w.say("%s loads %s on %s", tk.ID, model, id)
	w.reqs.Add(1)
	go func() {
		defer w.reqs.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := c.loadForTask(ctx, id, model, tk.ID)
		w.say("    %s: load of %s on %s: %v", tk.ID, model, id, err)
		w.moves.Add(1)
	}()
}

func (w *placeWorld) endTask() {
	if len(w.tasks) == 0 {
		return
	}
	i := w.rng.Intn(len(w.tasks))
	tk := w.tasks[i]
	w.tasks = append(w.tasks[:i], w.tasks[i+1:]...)
	tk.mu.Lock()
	tk.Status = "done"
	close(tk.done)
	tk.mu.Unlock()
	w.say("%s ends", tk.ID)
}

func (w *placeWorld) pause(id string, on bool) {
	sent := time.Now()
	w.mu.Lock()
	w.paused[id] = on
	delete(w.pausedAt, id)
	n := w.nodes[id]
	up := n.up && n.conn != nil
	n.heartbeatLocked()
	w.mu.Unlock()
	w.say("%s paused: %v", id, on)
	if !on || !up {
		return
	}
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		w.c.mu.Lock()
		hb := w.c.peekLiveLocked(id).hb
		read := hb != nil && hb.Paused && !hb.recv.Before(sent)
		w.c.mu.Unlock()
		if read {
			w.mu.Lock()
			if w.paused[id] {
				w.pausedAt[id] = time.Now()
			}
			w.mu.Unlock()
			return
		}
	}
}

// stop ends a node's program; start begins it anew. What it answered is lost with it.
func (w *placeWorld) stop(id string) {
	w.mu.Lock()
	w.stopLocked(w.nodes[id])
	delete(w.jobs, id)
	delete(w.pausedAt, id)
	w.mu.Unlock()
	if _, ok := w.pending[id]; ok {
		w.pending[id] = "?" // what became of the person's wish is not known any more
	}
	w.say("%s stops", id)
}

func (w *placeWorld) start(id string) {
	w.connect(id, true)
	w.say("%s starts", id)
}

func (w *placeWorld) restartController() {
	w.c.mu.Lock()
	for id, p := range w.c.pipelines {
		if p.byHand {
			w.pending[id] = "?" // a person's load that a restart cuts off is not done again (load_due.go)
		}
	}
	w.c.mu.Unlock()
	w.orderWorld.restartController()
	w.mu.Lock()
	clear(w.pausedAt)
	w.mu.Unlock()
	w.prepare()
	w.say("the controller restarts")
}

// pass moves the loan check's clock on and lets it look once, and has the role keeper look.
func (w *placeWorld) pass(d time.Duration) {
	w.ahead += d
	sent := time.Now()
	w.mu.Lock()
	for _, id := range w.ids {
		w.nodes[id].heartbeatLocked()
	}
	w.mu.Unlock()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		w.c.mu.Lock()
		read := true
		for _, lv := range w.c.lives {
			if lv.conn != nil && (lv.hb == nil || lv.hb.recv.Before(sent)) {
				read = false
			}
		}
		w.c.mu.Unlock()
		if read {
			break
		}
	}
	fill := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		w.c.fillLineup(ctx)
		cancel()
		w.quiet()
	}
	fill() // before the loan check too: a ready role must not take a node that waits for its own model
	w.c.loanPass(time.Now().Add(w.ahead))
	w.moves.Add(1)
	w.quiet()
	fill()
}

// quiet waits until no request runs, no model is being put back and the cluster rests.
func (w *placeWorld) quiet() {
	w.t.Helper()
	done := make(chan struct{})
	go func() { w.reqs.Wait(); close(done) }()
	for end, waiting := time.Now().Add(40*time.Second), true; waiting; {
		select {
		case <-done:
			waiting = false
		case <-time.After(20 * time.Millisecond):
			w.sweep()
			if time.Now().After(end) {
				w.fail("requests are still waiting after 40 seconds")
			}
		}
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		w.c.mu.Lock()
		busy := len(w.c.apiLoads) > 0
		for _, lv := range w.c.lives {
			busy = busy || lv.loanBack != nil || lv.placing != nil
		}
		w.c.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(end) {
			w.fail("a load that the controller started by itself never ended")
		}
	}
	w.rest()
}

// sweep does what the offline sweeper does after a minute, at once: a question on a node that is away is lost.
func (w *placeWorld) sweep() {
	down := map[string]bool{}
	w.mu.Lock()
	for id, n := range w.nodes {
		down[id] = !n.up
	}
	w.mu.Unlock()
	c := w.c
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, j := range c.jobs {
		if j.active() && down[j.NodeID] && c.peekLiveLocked(j.NodeID).conn == nil {
			c.finishJobLocked(j, "lost", errf("lost", true, "node offline for more than 60 s"))
		}
	}
}

// ---------- the rules ----------

// check brings the cluster to rest, gives every borrowed model the time to go back, and looks at the rules.
func (w *placeWorld) check() {
	w.t.Helper()
	w.quiet()
	// What a person asked for since the last rest is the node's own model from now on, when the node got there.
	w.mu.Lock()
	for id, want := range w.pending {
		n := w.nodes[id]
		switch {
		case want == "-" && n.up && n.loaded == "":
			w.own[id] = ""
		case want != "-" && want != "?" && n.up && n.loaded == want && n.err == "":
			w.own[id] = want
		default:
			delete(w.own, id)
		}
	}
	clear(w.pending)
	clear(w.hand)
	w.mu.Unlock()
	for range 4 {
		w.pass(45 * time.Minute)
	}
	w.mu.Lock()
	clear(w.hand)
	w.mu.Unlock()

	c := w.c
	var bad []string
	lent := map[string]bool{} // nodes that a task which still runs holds
	c.mu.Lock()
	for id, n := range c.nodes {
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil {
			for _, tk := range w.tasks {
				lent[id] = lent[id] || n.LoadPrefs.Loan.names(tk.ID)
			}
		}
		online := c.peekLiveLocked(id).conn != nil
		if r := c.peekLiveLocked(id).reserved; r != 0 {
			bad = append(bad, fmt.Sprintf("%d slots of %s are still held, and no request runs", r, id))
		}
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil && n.LoadPrefs.Loan.onlyRequests() && online {
			w.mu.Lock()
			held := w.paused[id]
			w.mu.Unlock()
			if !held {
				bad = append(bad, fmt.Sprintf("%s still runs %s, which a request borrowed it for hours ago, in place of its own %s", id, n.LoadPrefs.Loan.Model, n.LoadPrefs.Loan.prevName()))
			}
		}
	}
	if len(c.apiLoads) > 0 || c.copies.loading {
		bad = append(bad, "a load for a request is still noted as under way")
	}
	c.mu.Unlock()
	c.line.mu.Lock()
	if len(c.line.in) > 0 {
		bad = append(bad, fmt.Sprintf("%d calls still stand in line, and no request runs", len(c.line.in)))
	}
	c.line.mu.Unlock()

	w.mu.Lock()
	bad = append(bad, w.bad...)
	w.bad = nil
	for _, id := range w.ids {
		n := w.nodes[id]
		if len(w.jobs[id]) > 0 {
			bad = append(bad, fmt.Sprintf("%s still answers %d questions that nobody waits for", id, len(w.jobs[id])))
		}
		if id == placeManual && n.loads > w.handLoads[id] {
			bad = append(bad, fmt.Sprintf("%s is on Manual model control and was sent %d loads; a person asked for %d", id, n.loads, w.handLoads[id]))
		}
		if n.loaded == "big" {
			bad = append(bad, fmt.Sprintf("%s was made to load a model that does not fit its memory", id))
		}
		own, known := w.own[id]
		if !known || !n.up || n.conn == nil || w.paused[id] || lent[id] {
			continue
		}
		// A node's own model comes back after borrowed use. (A node that a person emptied may be given a model.)
		if own != "" && (n.loaded != own || n.err != "") {
			bad = append(bad, fmt.Sprintf("a person loaded %s on %s; hours after everything else ended it runs %q", own, id, n.loaded))
		}
	}
	w.mu.Unlock()
	if len(bad) > 0 {
		sort.Strings(bad)
		w.fail("%d rules broken:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
}

// served: with every node up and nothing in the way, a request for a model that fits is answered, and one for a
// model that fits nowhere is told so.
func (w *placeWorld) served() {
	w.t.Helper()
	for _, id := range w.ids {
		w.mu.Lock()
		up := w.nodes[id].up
		w.mu.Unlock()
		if !up {
			w.start(id)
		}
		w.pause(id, false)
	}
	for len(w.tasks) > 0 {
		w.endTask()
	}
	w.say("everything is put in order")
	w.check()
	time.Sleep(2 * modelBackWait) // every node has had the time to say what it loads by itself
	w.c.mu.Lock()
	for _, lv := range w.c.lives {
		lv.cooldown = time.Time{} // a node on which a call failed is left alone for some seconds: those have passed
	}
	w.c.mu.Unlock()
	for _, model := range []string{"m", "x", "v"} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		run, _, err := w.c.apiAcquire(ctx, model, false)
		cancel()
		if err != nil {
			w.fail("everything is in order, and a request for %s was not answered: %v", model, err)
		}
		run.release()
		w.say("a request for %s: %s", model, run.node)
		w.quiet()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, _, err := w.c.apiAcquire(ctx, "big", false)
	late := ctx.Err() != nil
	cancel()
	if err == nil || late || !strings.Contains(err.Error(), "fit") {
		w.fail("a request for a model that fits on no node must be told so at once; it got: %v", err)
	}
	w.check()
}

func (w *placeWorld) event() {
	id := w.pick()
	w.mu.Lock()
	up := w.nodes[id].up
	paused := w.paused[id]
	w.mu.Unlock()
	models := []string{"m", "x", "v"}
	switch k := w.rng.Intn(100); {
	case k < 12:
		w.load(id, models[w.rng.Intn(2)])
	case k < 17:
		w.unload(id)
	case k < 37:
		w.api(models[w.rng.Intn(3)])
	case k < 45:
		w.api("")
	case k < 50:
		w.pinned(id)
	case k < 58:
		w.picture()
	case k < 60:
		w.api("big")
	case k < 68:
		if id != placeManual && !paused { // a task's plan leaves both out (planTaskModels)
			w.task(id, models[w.rng.Intn(3)])
		}
	case k < 73:
		w.endTask()
	case k < 80:
		if up {
			w.stop(id)
			if w.rng.Intn(2) == 0 {
				w.start(id)
			}
		} else {
			w.start(id)
		}
	case k < 84:
		if up {
			w.mu.Lock()
			w.cutLocked(w.nodes[id])
			w.mu.Unlock()
			time.Sleep(time.Duration(w.rng.Intn(4)) * time.Millisecond)
			w.connect(id, false)
			if _, ok := w.pending[id]; ok {
				w.pending[id] = "?" // a person's load that was under way fails with the connection, and is not done again
			}
			w.say("%s lost its connection for a moment", id)
		}
	case k < 90:
		w.pause(id, !paused)
	case k < 93:
		w.quiet() // requests of the old controller would be told nothing
		w.restartController()
	case k < 97:
		w.pass(45 * time.Minute)
	default:
		time.Sleep(time.Duration(1+w.rng.Intn(10)) * time.Millisecond)
	}
}

// opening plays the start of an order by the book: cases that random events reach too seldom.
func (w *placeWorld) opening(kind int64) {
	w.t.Helper()
	switch kind {
	case 1: // The node that has a model is taken by something else, and a request for that model borrows another node.
		w.load("a", "m")
		w.load("b", "x")
		w.check()
		w.load("a", "v") // a's usual model, m, is nowhere now
		w.quiet()
		w.api("m") // loads m on a node in place of its own model
		w.check()  // which comes back
	case 2: // A person loads while a request's own load is on its way to the node.
		w.load("a", "m")
		w.check()
		w.slow.Store(int64(30 * time.Millisecond))
		w.api("x")
		time.Sleep(10 * time.Millisecond)
		for _, id := range []string{"a", "b", "c", "d"} {
			w.load(id, "m")
		}
		w.slow.Store(0)
		w.check()
	case 4: // A load waits for a node's calls to end, and gives up when they do not: it never stops a model that answers.
		w.load("a", "m")
		w.check()
		w.long.Store(int64(900 * time.Millisecond)) // longer than a load waits (prepareFreeWait)
		w.pinned("a")
		for began := time.Now(); time.Since(began) < 5*time.Second; time.Sleep(5 * time.Millisecond) {
			w.mu.Lock()
			with := len(w.jobs["a"]) > 0
			w.mu.Unlock()
			if with {
				break // the question is with the node, and takes long
			}
		}
		w.long.Store(0)
		w.task("a", "x")
		w.quiet()
		w.endTask()
		w.check()
	case 3: // A task borrows a node, then a chat borrows it too: the node still goes back to its own model.
		w.load("a", "m")
		w.check()
		w.task("a", "x")
		w.quiet()
		w.picture()
		w.quiet()
		w.endTask()
		w.check()
	}
}

func runPlaceOrder(t *testing.T, seed int64, events int) {
	w := newPlaceWorld(t, seed)
	if seed%3 == 1 {
		w.slow.Store(int64(15 * time.Millisecond))
	}
	w.opening(seed % 5)
	for i := 0; i < events; i++ {
		w.event()
		if w.rng.Intn(6) == 0 {
			w.check()
		}
	}
	w.check()
	w.served()
}

func TestPlaceOrders(t *testing.T) {
	was := []time.Duration{apiWait, chatSwitchCool, prepareFreeWait, modelBackWait, apiFailWait, loanExpiry, loanUnload, nodeAwayMax}
	wasTries := loanTries
	apiWait, chatSwitchCool, prepareFreeWait, modelBackWait, apiFailWait = 400*time.Millisecond, 20*time.Millisecond, 300*time.Millisecond, 30*time.Millisecond, 30*time.Millisecond
	loanExpiry, loanUnload, loanTries, nodeAwayMax = 100000*time.Hour, 2*time.Second, 1000, 150*time.Millisecond
	t.Cleanup(func() {
		apiWait, chatSwitchCool, prepareFreeWait, modelBackWait, apiFailWait, loanExpiry, loanUnload, nodeAwayMax = was[0], was[1], was[2], was[3], was[4], was[5], was[6], was[7]
		loanTries = wasTries
	})
	llamaReleases(t, nil, "b200")
	orders, events := 12, 40
	if s := os.Getenv("OUTPOST_PLACE_ORDERS"); s != "" {
		if orders, _ = strconv.Atoi(s); orders < 1 {
			t.Fatalf("OUTPOST_PLACE_ORDERS=%q is not a number of orders", s)
		}
	}
	var seeds []int64
	if s := os.Getenv("OUTPOST_PLACE_SEED"); s != "" {
		seed, _ := strconv.ParseInt(s, 10, 64)
		seeds = append(seeds, seed)
	} else {
		for i := range orders {
			seeds = append(seeds, int64(2000+i))
		}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) { runPlaceOrder(t, seed, events) })
	}
}
