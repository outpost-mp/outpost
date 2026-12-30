package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Many random orders of what can happen to a pool, run against a controller with its real node hub, its real load and
// unload handlers and its real pool keeper. The nodes are stand-ins (orderNode) that do what a node does with each
// message, in a few lines each. After every few events the cluster is left to come to rest, and the rules of
// docs/pool-rules.md are checked. A failure prints its seed and the events up to it:
//
//	OUTPOST_POOL_SEED=1234 go test ./cmd/outpost -run TestPoolOrders
//	OUTPOST_POOL_ORDERS=500 go test ./cmd/outpost -run TestPoolOrders   (more orders than the usual run)

const (
	orderNew = "1.9.0" // a node that looks for its helpers before it stops its model, and knows model.back
	orderOld = "1.5.0" // one from before both
)

// orderNode stands in for a node. All of it is guarded by orderWorld.mu.
type orderNode struct {
	w       *orderWorld
	id, key string
	up      bool
	gone    bool // removed from the cluster
	conn    *websocket.Conn
	end     context.CancelFunc
	run     int
	version string
	disk    map[string]bool
	loaded  string   // the model its server was started for
	peers   []string // the tokens of the helpers that model uses
	err     string   // why that server does not answer; "" while it does
	saved   string   // autoload.json: the model to load after a restart, and what model.back loads
	lending string   // the token it lends its memory under; kept over a restart, as rpc.json is
	blocked bool     // a firewall keeps other nodes from its peer port
	late    bool     // a pooled model here fails after the running one was stopped

	busy  func() bool      // its model is answering, so it refuses a load; nil: never
	more  func(*Heartbeat) // place_orders_test.go: what its reports say besides (paused, answering)
	inbox chan orderMsg
	mail  [][]byte // reports that wait for a connection, as a node keeps them (link.go)
	loads int      // model.load messages
	downs int      // how often a model that answered was taken down by a message of the controller
}

// orderMsg is a message from the controller, and the run of the node's program that read it.
type orderMsg struct {
	env Envelope
	run int
}

type orderWish struct {
	kind  string // "load", "unload", "lend", "" (nothing is known)
	model string
	pool  []string
	known bool   // prev is what the node ran before this load
	prev  string // autoload.json then: the only other model the node may run when the load failed
}

type orderWorld struct {
	t       *testing.T
	seed    int64
	quit    chan struct{} // closed when the test ends
	rested  bool          // the next load starts from a cluster at rest, so what the node ran before is known
	rng     *rand.Rand
	dir     string
	c       *Controller
	srv     *httptest.Server
	serving *sync.WaitGroup // the node connections the controller's side still handles
	last    map[string]time.Time
	warned  map[string]bool
	pooling bool
	calm    bool                             // nothing is wrong with the nodes in this order: pools load, and stay up until something stops them
	also    func(n *orderNode, env Envelope) // called with mu held for every message a node works on, before it does
	hello   func(n *orderNode, h *Hello)     // called with mu held: what a node's hello says besides
	clock   atomic.Int64                     // how far poolNow is ahead, as a time.Duration

	mu      sync.Mutex
	nodes   map[string]*orderNode
	ids     []string
	wish    map[string]orderWish
	deleted map[string]bool // node+"/"+model that a person deleted there
	unheard map[string]bool // nodes that were sent an unload, which a lost connection or the end of their program may still swallow
	story   []string
	slow    atomic.Int64 // the longest that a node takes for a load or to begin lending, in nanoseconds
	busy    atomic.Int64 // messages that stand-in nodes are working on
	moves   atomic.Int64 // counts everything that happens, to see when nothing does
}

func (w *orderWorld) say(format string, a ...any) {
	w.mu.Lock()
	w.story = append(w.story, fmt.Sprintf(format, a...))
	w.mu.Unlock()
}

func (w *orderWorld) fail(format string, a ...any) {
	w.t.Helper()
	w.mu.Lock()
	story := strings.Join(w.story, "\n  ")
	var state []string
	for _, id := range w.ids {
		n := w.nodes[id]
		state = append(state, fmt.Sprintf("%s: up=%v gone=%v v=%s loaded=%q err=%q saved=%q lending=%v blocked=%v late=%v disk=%v", id, n.up, n.gone, n.version, n.loaded, n.err, n.saved, n.lending != "", n.blocked, n.late, n.disk))
	}
	w.mu.Unlock()
	w.c.mu.Lock()
	for _, id := range w.ids {
		if n := w.c.nodes[id]; n != nil {
			prefs := ""
			if n.LoadPrefs != nil {
				prefs = n.LoadPrefs.Name
			}
			lv := w.c.liveLocked(id)
			state = append(state, fmt.Sprintf("record %s: pool=%v prefs=%q due=%v gave=%v fails=%d stale=%v online=%v", id, n.Pool, prefs, n.PoolDue, n.PoolGave != nil, lv.poolFails, !lv.poolStale.IsZero(), lv.conn != nil))
		}
	}
	w.c.mu.Unlock()
	w.t.Fatalf("%s\n\nevents:\n  %s\n\nstate:\n  %s", fmt.Sprintf(format, a...), story, strings.Join(state, "\n  "))
}

// newController makes a controller on the world's data folder, as a start of the program would.
func (w *orderWorld) newController() *Controller {
	c := &Controller{dataDir: w.dir, nodes: map[string]*NodeRec{}, models: map[string]*ModelRec{}, pipelines: map[string]*pipeline{}, jobs: map[string]*JobRec{}}
	c.settings = defaultSettings()
	on := w.pooling
	c.settings.PoolingEnabled = &on
	c.settings.KeepModelCopies = true
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	c.runtimes = map[string]*RuntimeRec{gapPoolHello().Runtime.Variant: {Build: "b200", Repo: llamaDefaultRepo}}
	for _, name := range []string{"m", "x"} {
		c.models[name] = &ModelRec{Name: name, Status: "ready", Storage: "controller", Files: []ModelFile{{Path: name + ".gguf", Bytes: 1000}}, BytesTotal: 1000, Ctx: 4096}
	}
	if err := c.loadNodes(); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *orderWorld) serve() {
	c, wg := w.c, &sync.WaitGroup{}
	w.serving = wg
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		wg.Add(1)
		defer wg.Done()
		c.handleNodeWS(rw, r)
	}))
}

func newOrderWorld(t *testing.T, seed int64, ids ...string) *orderWorld {
	w := &orderWorld{t: t, seed: seed, quit: make(chan struct{}), rng: rand.New(rand.NewSource(seed)), dir: t.TempDir(), pooling: true, last: map[string]time.Time{}, warned: map[string]bool{},
		nodes: map[string]*orderNode{}, ids: ids, wish: map[string]orderWish{}, deleted: map[string]bool{}, unheard: map[string]bool{}}
	w.c = w.newController()
	for _, id := range ids {
		n := &orderNode{w: w, id: id, key: "key-" + id, version: orderNew, disk: map[string]bool{"m": true, "x": true}, inbox: make(chan orderMsg, 256)}
		w.nodes[id] = n
		go n.work()
		w.c.nodes[id] = &NodeRec{ID: id, Name: "node-" + id, KeyHash: hashSecret("node", n.key)}
	}
	w.c.mu.Lock()
	w.c.saveNodesLocked()
	w.c.mu.Unlock()
	w.serve()
	t.Cleanup(func() {
		w.stopController()
		close(w.quit)
	})
	for _, id := range ids {
		w.connect(id, true)
	}
	return w
}

// ---------- the stand-in node ----------

func (n *orderNode) old() bool { return n.version == orderOld }

func (n *orderNode) helloLocked() Hello {
	h := *gapPoolHello()
	h.Protocol, h.Hostname, h.AgentVersion = []int{ProtocolVersion}, "node-"+n.id, n.version
	h.Features = nil
	if !n.old() { // an old node does not say which run of its program it is, and its reports are not numbered
		h.RunID, h.Features = n.id+"-"+strconv.Itoa(n.run), []string{linkFeature, featSaysPooled}
	}
	if n.loaded != "" && n.err == "" {
		h.LoadedModel = n.loaded
	}
	for name := range n.disk {
		h.Models = append(h.Models, ModelInfo{Name: name, Bytes: 1000})
	}
	sort.Slice(h.Models, func(i, j int) bool { return h.Models[i].Name < h.Models[j].Name })
	if n.w.hello != nil {
		n.w.hello(n, &h)
	}
	return h
}

func (n *orderNode) sendLocked(typ string, body any) {
	if !n.up || n.conn == nil {
		return
	}
	b, _ := newEnvelope(typ, body)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = n.conn.Write(ctx, websocket.MessageText, b)
	n.w.moves.Add(1)
}

func (n *orderNode) heartbeatLocked() {
	hb := Heartbeat{LoadedModel: n.loaded, InferenceRdy: n.loaded != "" && n.err == "", LlamaError: n.err, LoadedPooled: n.loaded != "" && len(n.peers) > 0 && !n.old()}
	if n.lending != "" {
		hb.RPCEndpoint = "127.0.0.1:50052"
	}
	if n.more != nil {
		n.more(&hb)
	}
	n.sendLocked("node.heartbeat", hb)
}

// statusLocked reports how an operation ended. Without a connection the report waits for the next one.
func (n *orderNode) statusLocked(op, target, state, msg string) {
	if n.up && n.conn == nil {
		b, _ := newEnvelope("node.op_status", OpStatus{Op: op, Target: target, State: state, Error: msg})
		n.mail = append(n.mail, b)
		return
	}
	n.sendLocked("node.op_status", OpStatus{Op: op, Target: target, State: state, Error: msg})
}

// takeDownLocked stops the node's model, and counts it when that model answered.
func (n *orderNode) takeDownLocked() {
	if n.loaded != "" && n.err == "" {
		n.downs++
	}
	n.loaded, n.peers, n.err = "", nil, ""
}

// lostLocked is what the main nodes see when the helper that lent under token is not there any more: llama-server ends.
// told: the controller told the helper to stop or to lend anew, so it is the controller that took the model down.
func (w *orderWorld) lostLocked(token string, told bool) {
	if token == "" {
		return
	}
	for _, m := range w.nodes {
		if m.loaded != "" && m.err == "" && slices.Contains(m.peers, token) {
			if told {
				m.downs++
			}
			m.err = "the connection to a helper, " + helperLost + ", and llama-server stops then"
			m.heartbeatLocked()
		}
	}
}

// reachesLocked says whether a main node reaches the helper that lends under token.
func (w *orderWorld) reachesLocked(token string) bool {
	for _, h := range w.nodes {
		if h.lending == token && h.up && !h.blocked {
			return true
		}
	}
	return false
}

// work does what the controller asks, one message after the other in the order they came, as a node's tickets see to.
func (n *orderNode) work() {
	for {
		select {
		case m := <-n.inbox:
			n.handle(m.env, m.run)
			n.w.moves.Add(1)
			n.w.busy.Add(-1)
		case <-n.w.quit:
			return
		}
	}
}

func (n *orderNode) handle(env Envelope, run int) {
	w := n.w
	if d := w.slow.Load(); d > 0 && (env.Type == "model.load" || env.Type == "rpc.start" || env.Type == "model.push") {
		time.Sleep(time.Duration(rand.Int63n(d))) // a load takes its time, and other things happen meanwhile
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !n.up || n.run != run { // the program that read it has ended
		w.story = append(w.story, fmt.Sprintf("    (%s had stopped before it did %s)", n.id, env.Type))
		return
	}
	w.story = append(w.story, fmt.Sprintf("    %s does %s %s", n.id, env.Type, orderBody(env)))
	if w.also != nil {
		w.also(n, env) // place_orders_test.go: jobs, and what a load does to them
	}
	switch env.Type {
	case "model.load":
		var ml ModelLoad
		if json.Unmarshal(env.Body, &ml) != nil {
			return
		}
		n.loads++
		if !n.disk[ml.Name] {
			n.statusLocked("model.load", ml.Name, "failed", "the model's files are not on this node")
			return
		}
		if n.busy != nil && n.loaded != "" && n.busy() {
			n.statusLocked("model.load", ml.Name, "failed", errAnswering.Error())
			return
		}
		var tokens []string
		for _, p := range ml.RPCPeers {
			tokens = append(tokens, p.Token)
		}
		if len(tokens) > 0 {
			reach := !slices.ContainsFunc(tokens, func(tok string) bool { return !w.reachesLocked(tok) })
			if n.old() {
				n.takeDownLocked() // it stopped its model before it looked for the helpers
			}
			if !reach {
				msg := "this node cannot reach a helper, which is to lend this model memory, on port 8444"
				if !n.old() {
					msg += ". " + helperUnreached // it looked before it stopped anything
				}
				if n.old() {
					n.err = msg
				}
				n.statusLocked("model.load", ml.Name, "failed", msg)
				n.heartbeatLocked()
				return
			}
			if n.late {
				n.takeDownLocked()
				n.err = "llama-server ended while it loaded the model"
				n.statusLocked("model.load", ml.Name, "failed", n.err)
				n.heartbeatLocked()
				return
			}
		}
		n.takeDownLocked()
		n.loaded, n.peers, n.saved = ml.Name, tokens, ml.Name
		if len(tokens) > 0 {
			n.saved = "" // a pool's tokens stay off the disk: the controller starts pooled models
		}
		n.heartbeatLocked() // before the "ready", as a real node does (node_llama.go): a request that waited for the load finds the model
		n.statusLocked("model.load", ml.Name, "ready", "")
	case "model.unload":
		n.takeDownLocked()
		n.saved = ""
		n.statusLocked("model.unload", "", "done", "")
		n.heartbeatLocked()
	case "model.back":
		if !n.old() && (n.loaded == "" || n.err != "") && n.saved != "" && n.disk[n.saved] {
			n.loaded, n.peers, n.err = n.saved, nil, ""
			n.heartbeatLocked()
			n.statusLocked("model.load", n.loaded, "ready", "")
		}
	case "rpc.start":
		var rs RPCStart
		if json.Unmarshal(env.Body, &rs) != nil {
			return
		}
		n.takeDownLocked() // lending replaces the node's own model
		n.saved = ""
		if n.lending != rs.Token {
			w.lostLocked(n.lending, true)
		}
		n.lending = rs.Token
		n.heartbeatLocked()
		n.statusLocked("rpc", "serve", "ready", "")
	case "rpc.stop":
		w.lostLocked(n.lending, true)
		n.lending = ""
		n.heartbeatLocked()
		n.statusLocked("rpc", "serve", "done", "")
	case "model.remove":
		var mr ModelRemove
		if json.Unmarshal(env.Body, &mr) == nil && n.loaded != mr.Name {
			delete(n.disk, mr.Name)
			n.sendLocked("node.hello_update", n.helloLocked())
		}
	case "model.push", "model.fetch":
		var m struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(env.Body, &m) == nil {
			n.disk[m.Name] = true
			n.sendLocked("node.hello_update", n.helloLocked())
			n.statusLocked(env.Type, m.Name, "done", "")
		}
	case "runtime.install":
		var ri RuntimeInstall
		if json.Unmarshal(env.Body, &ri) == nil {
			n.statusLocked("runtime", ri.Variant, "done", "")
		}
	case "node.remove":
		n.gone = true
		w.stopLocked(n)
	}
}

// orderBody is the part of a message that tells one from another in the list of events.
func orderBody(env Envelope) string {
	var b struct {
		Name     string    `json:"name"`
		RPCPeers []RPCPeer `json:"rpc_peers"`
	}
	_ = json.Unmarshal(env.Body, &b)
	if len(b.RPCPeers) > 0 {
		return fmt.Sprintf("%s with %d helpers", b.Name, len(b.RPCPeers))
	}
	return b.Name
}

// stopLocked ends the node's program: its model and what it lent go with it.
func (w *orderWorld) stopLocked(n *orderNode) {
	if !n.up {
		return
	}
	w.swallowedLocked(n)
	n.up = false
	if n.end != nil {
		n.end()
	}
	if n.conn != nil {
		n.conn.CloseNow()
	}
	n.loaded, n.peers, n.err, n.mail = "", nil, "", nil
	w.lostLocked(n.lending, false)
}

// swallowedLocked: an unload that was sent to the node a moment ago may never be read now, and then the node goes on with
// its model (a node that restarts loads it again).
func (w *orderWorld) swallowedLocked(n *orderNode) {
	if w.unheard[n.id] {
		w.wish[n.id] = orderWish{}
	}
}

// cutLocked drops the node's connection to the controller; its program runs on.
func (w *orderWorld) cutLocked(n *orderNode) {
	w.swallowedLocked(n)
	if n.end != nil {
		n.end()
	}
	if n.conn != nil {
		n.conn.CloseNow()
	}
	n.conn, n.end = nil, nil
}

// connect brings the node's connection up. fresh: its program starts (a new run), and loads what it saved.
func (w *orderWorld) connect(id string, fresh bool) {
	w.mu.Lock()
	n := w.nodes[id]
	if n.gone {
		w.mu.Unlock()
		return
	}
	if fresh {
		n.run++
		n.loaded, n.peers, n.err = "", nil, ""
	}
	run := n.run
	hello, _ := newEnvelope("node.hello", n.helloLocked())
	url, key := "ws"+strings.TrimPrefix(w.srv.URL, "http"), n.key
	w.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		cancel()
		w.fail("node %s cannot connect: %v", id, err)
	}
	conn.SetReadLimit(8 << 20)
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		cancel()
		w.fail("node %s cannot say hello: %v", id, err)
	}
	if _, _, err := conn.Read(ctx); err != nil { // the welcome
		cancel()
		w.fail("node %s got no welcome: %v", id, err)
	}
	w.mu.Lock()
	n.conn, n.end, n.up = conn, cancel, true
	for _, b := range n.mail {
		_ = conn.Write(ctx, websocket.MessageText, b)
	}
	n.mail = nil
	n.sendLocked("node.mail_sent", struct{}{})
	if fresh && n.saved != "" && n.disk[n.saved] {
		n.loaded = n.saved // what it ran before, loaded by itself
	}
	n.heartbeatLocked()
	w.mu.Unlock()
	go func() {
		for {
			_, b, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) != nil {
				continue
			}
			w.busy.Add(1)
			w.moves.Add(1)
			n.inbox <- orderMsg{env, run}
		}
	}()
}

// ---------- the world ----------

// stopController ends the controller: its setups stop where they are and its connections close.
func (w *orderWorld) stopController() {
	c := w.c
	controllerClosing.Store(true) // as its program does when it is told to end; one that is killed runs nothing of what follows
	defer controllerClosing.Store(false)
	c.mu.Lock()
	for _, p := range c.pipelines {
		p.cancel()
	}
	c.mu.Unlock()
	// The controller's end closes, as when its program ends: what it had sent still arrives. (The HTTP server does not
	// close a connection that was taken over from it.)
	c.mu.Lock()
	var conns []*nodeConn
	for _, lv := range c.lives {
		if lv.conn != nil {
			conns = append(conns, lv.conn)
		}
	}
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, nc := range conns {
		wg.Go(func() { _ = nc.conn.Close(websocket.StatusGoingAway, "the controller stops") })
	}
	wg.Wait()
	w.serving.Wait()
	w.mu.Lock()
	for _, n := range w.nodes {
		w.cutLocked(n)
	}
	w.mu.Unlock()
	w.srv.Close()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		c.mu.Lock()
		left := len(c.pipelines)
		c.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(end) {
			w.fail("a setup of the stopped controller never ended")
		}
	}
	c.flushState()
}

// restartController starts the controller's program again. The nodes run on and connect to the new one.
func (w *orderWorld) restartController() {
	w.mu.Lock()
	var back []string
	for _, id := range w.ids {
		if n := w.nodes[id]; n.up {
			back = append(back, id)
		}
	}
	w.c.mu.Lock()
	for id, p := range w.c.pipelines {
		if rec := w.c.nodes[id]; p.byHand && rec != nil && len(rec.Pool) == 0 {
			w.wish[id] = orderWish{} // a load without a pool that a restart cuts off is not done again: the Nodes page says so (load_due.go)
		}
	}
	w.c.mu.Unlock()
	w.mu.Unlock()
	w.stopController()
	w.c = w.newController()
	w.last, w.warned = map[string]time.Time{}, map[string]bool{}
	w.serve()
	w.rng.Shuffle(len(back), func(i, j int) { back[i], back[j] = back[j], back[i] })
	for _, id := range back {
		w.connect(id, false)
	}
}

// rest waits until nothing happens any more: no setup runs on the controller and no node has a message to work on.
func (w *orderWorld) rest() {
	w.t.Helper()
	end := time.Now().Add(30 * time.Second)
	quiet, was, began := 0, int64(-1), w.moves.Load()
	looked, gap := time.Now(), time.Duration(0) // the longest time between two looks: long when the machine itself stood still
	for quiet < 3 {
		time.Sleep(4 * time.Millisecond)
		gap, looked = max(gap, time.Since(looked)), time.Now()
		w.c.mu.Lock()
		setups := len(w.c.pipelines)
		w.c.mu.Unlock()
		if now := w.moves.Load(); setups == 0 && w.busy.Load() == 0 && now == was {
			quiet++
		} else {
			quiet, was = 0, now
		}
		if time.Now().After(end) {
			w.fail("the cluster does not come to rest: %d setups still run on the controller, nodes work on %d messages, %d things happened meanwhile, and the longest time between two looks was %s",
				setups, w.busy.Load(), w.moves.Load()-began, gap)
		}
	}
	w.mu.Lock()
	clear(w.unheard)
	w.mu.Unlock()
}

// pass moves the clock on and lets the pool keeper look once.
func (w *orderWorld) pass(d time.Duration) {
	w.clock.Add(int64(d))
	sent := time.Now()
	w.mu.Lock()
	for _, id := range w.ids {
		w.nodes[id].heartbeatLocked()
	}
	w.mu.Unlock()
	// The pool keeper looks once the controller has read those reports, however slow this machine is.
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
	w.c.poolKeeperPass(w.last, w.warned)
	w.moves.Add(1)
}

// settle gives the pool keeper hours, so that everything it will do by itself is done.
func (w *orderWorld) settle(rounds int) {
	w.t.Helper()
	w.rest()
	for range rounds {
		w.pass(2 * time.Hour)
		w.rest()
	}
}

func (w *orderWorld) pick() string { return w.ids[w.rng.Intn(len(w.ids))] }

func (w *orderWorld) request(method, path string, vals map[string]string, body string, h func(http.ResponseWriter, *http.Request)) int {
	code, _ := w.requestSaid(method, path, vals, body, h)
	return code
}

func (w *orderWorld) requestSaid(method, path string, vals map[string]string, body string, h func(http.ResponseWriter, *http.Request)) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range vals {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	w.moves.Add(1)
	return rec.Code, rec.Body.String()
}

// helpersOf is the pool that the controller's record of a node names.
func (w *orderWorld) helpersOf(id string) []string {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	if n := w.c.nodes[id]; n != nil {
		return slices.Clone(n.Pool)
	}
	return nil
}

// freeLocked: the node's earlier helpers are nobody's any more.
func (w *orderWorld) freed(helpers, keep []string) {
	for _, h := range helpers {
		if !slices.Contains(keep, h) && w.wish[h].kind == "lend" {
			w.wish[h] = orderWish{} // it may never have begun to lend, and then it still runs its own model
		}
	}
}

// load is a person's Load of a model on a node, alone or with a pool. It says whether the controller took it.
func (w *orderWorld) load(id, model string, pool []string) bool {
	was := w.helpersOf(id)
	w.mu.Lock()
	prev := w.nodes[id].saved
	w.mu.Unlock()
	defer func() { w.rested = false }()
	b, _ := json.Marshal(map[string]any{"name": model, "pool": pool})
	w.c.mu.Lock()
	own := w.c.pipelines[id] != nil && !w.c.pipelines[id].auto // a person's own setup runs there
	w.c.mu.Unlock()
	code, said := w.requestSaid("POST", "/load", map[string]string{"id": id}, string(b), w.c.handleLoadModel)
	w.say("load %s on %s with %v: %d", model, id, pool, code)
	if code != 200 && !own && strings.Contains(said, "already setting up a model") {
		w.fail("a person's load on %s was refused because of a setup that no person started: %s", id, said)
	}
	if code == 200 {
		w.mu.Lock()
		w.freed(was, pool)
		w.wish[id] = orderWish{kind: "load", model: model, pool: pool, known: w.rested, prev: prev}
		for _, h := range pool {
			w.wish[h] = orderWish{kind: "lend"}
		}
		delete(w.deleted, id+"/"+model)
		w.mu.Unlock()
	}
	return code == 200
}

// remove is a person's Delete of a model from a node.
func (w *orderWorld) remove(id, model string) {
	w.mu.Lock()
	n := w.nodes[id]
	w.mu.Unlock()
	w.rest() // what the node has loaded at this moment decides whether it deletes
	w.mu.Lock()
	held := n.loaded == model || !n.up
	w.mu.Unlock()
	was := w.helpersOf(id)
	code := w.request("DELETE", "/model", map[string]string{"id": id, "name": model}, "", w.c.handleRemoveNodeModel)
	w.say("delete %s from %s: %d (in use or offline: %v)", model, id, code, held)
	w.rest()
	if code == 200 && !held {
		w.mu.Lock()
		w.deleted[id+"/"+model] = true
		if ws := w.wish[id]; ws.kind == "load" && ws.model == model {
			w.wish[id] = orderWish{}
			if len(w.helpersOf(id)) == 0 {
				w.freed(was, nil)
			}
		}
		w.mu.Unlock()
	}
}

// set changes what is wrong with a node: a firewall in front of it, or pooled loads that fail late on it.
func (w *orderWorld) set(id string, blocked, late bool) {
	w.mu.Lock()
	n := w.nodes[id]
	if blocked && !n.blocked {
		w.lostLocked(n.lending, false)
	}
	n.blocked, n.late = blocked, late
	w.mu.Unlock()
	w.say("%s blocked: %v, pooled loads fail late: %v", id, blocked, late)
}

// again stops a node's program and starts it.
func (w *orderWorld) again(id string) {
	w.mu.Lock()
	w.stopLocked(w.nodes[id])
	w.mu.Unlock()
	w.connect(id, true)
	w.say("%s starts again", id)
}

// opening plays the start of an order by the book: the cases that the earlier fixes were made for, which random
// events alone reach too seldom. The random events go on from where it ends.
func (w *orderWorld) opening(kind int64) {
	w.t.Helper()
	switch kind {
	case 2: // A pool that fails late, on a node that ran another model: the node gets that model back, whoever tried.
		w.load("a", "x", nil)
		w.rest()
		w.set("a", false, true)
		w.load("a", "m", []string{"b"})
		w.rest()
		w.left("after a person's pooled load that failed late")
		w.again("b") // something changed, so the pool keeper tries once
		w.settle(2)
		w.left("after the pool keeper's try that failed late")
		w.check(false) // and with nothing new, the model that answers in the pool's place is left alone
	case 3: // A person loads while the pool keeper's own try is under way: the person wins.
		w.set("b", true, false)
		w.load("a", "m", []string{"b"})
		w.settle(1)
		w.set("b", false, false)
		w.slow.Store(int64(20 * time.Millisecond))
		w.pass(3 * time.Hour)
		if !w.load("a", "x", nil) {
			w.fail("a person's load during the pool keeper's try was not taken")
		}
		if w.seed%2 == 0 {
			w.slow.Store(0)
		}
		w.check(false)
	case 5: // A firewall kept a pool from forming, and is opened: the pool comes up by itself, although another model answers.
		w.load("a", "x", nil)
		w.rest()
		w.set("b", true, false)
		w.load("a", "m", []string{"b"})
		w.settle(2)
		w.mu.Lock()
		kept := w.nodes["a"].loaded == "x" && w.nodes["a"].downs == 0
		w.mu.Unlock()
		if !kept {
			w.fail("a pool that could not form took down the model that answered")
		}
		w.set("b", false, false)
		w.settle(2)
		w.mu.Lock()
		up := w.nodes["a"].loaded == "m" && len(w.nodes["a"].peers) == 1 && w.nodes["a"].err == ""
		w.mu.Unlock()
		if !up {
			w.fail("the firewall is open again, and the pool was not tried")
		}
		w.check(false)
	case 4: // A person deletes the model of a pool that fails: the pool ends, and nothing brings the model back.
		w.set("b", true, false)
		w.load("a", "m", []string{"b"})
		w.settle(1)
		w.remove("a", "m")
		w.set("b", false, false)
		w.check(false)
	}
}

// event does one random thing to the cluster.
func (w *orderWorld) event() {
	id := w.pick()
	w.mu.Lock()
	n := w.nodes[id]
	up, gone := n.up, n.gone
	w.mu.Unlock()
	if gone {
		return
	}
	k := w.rng.Intn(100)
	if w.calm && (k >= 32 && k < 38 || k >= 60 && k < 72 || k >= 78 && k < 83) {
		k = 22 + w.rng.Intn(4) // nothing goes wrong by itself in a calm order: no firewall, no late failure, nothing deleted or switched off
	}
	switch {
	case k < 22: // a person loads a model, alone or with a pool
		model := []string{"m", "x"}[w.rng.Intn(2)]
		var pool []string
		for _, h := range w.ids {
			if h != id && len(pool) < 2 && w.rng.Intn(3) == 0 {
				pool = append(pool, h)
			}
		}
		if w.rng.Intn(2) == 0 {
			w.rest()
			w.rested = true
		}
		w.load(id, model, pool)
	case k < 32: // a person unloads
		was := w.helpersOf(id)
		code := w.request("POST", "/unload", map[string]string{"id": id}, "", w.c.handleUnloadModel)
		w.say("unload %s: %d", id, code)
		w.mu.Lock()
		if code == 200 {
			w.freed(was, nil)
			if w.wish[id].kind != "lend" { // a helper keeps lending: Unload there is for its own model
				w.wish[id] = orderWish{kind: "unload"}
				w.unheard[id] = true
			}
		} else {
			w.wish[id] = orderWish{} // the node was not told: it may still run the model when it is back
		}
		w.mu.Unlock()
	case k < 38: // a person deletes a model from a node
		model := []string{"m", "x"}[w.rng.Intn(2)]
		w.remove(id, model)
	case k < 48: // a node's program stops, or starts again
		if up {
			w.mu.Lock()
			w.stopLocked(n)
			w.mu.Unlock()
			w.say("%s stops", id)
			if w.rng.Intn(2) == 0 {
				time.Sleep(time.Duration(w.rng.Intn(4)) * time.Millisecond)
				w.connect(id, true)
				w.say("%s starts again", id)
			}
		} else {
			w.connect(id, true)
			w.say("%s starts", id)
		}
	case k < 54: // the connection to the controller drops for a moment; the node's program runs on
		if up {
			quiet := w.quiet()
			w.mu.Lock()
			w.cutLocked(n)
			w.mu.Unlock()
			time.Sleep(time.Duration(w.rng.Intn(4)) * time.Millisecond)
			w.connect(id, false)
			w.say("%s lost its connection for a moment", id)
			quiet("the connection of " + id + " to the controller dropped for a moment")
		}
	case k < 60: // another version of Outpost on a node: an update, or a rollback
		w.mu.Lock()
		if n.version == orderNew {
			n.version = orderOld
		} else {
			n.version = orderNew
		}
		v := n.version
		w.stopLocked(n)
		w.mu.Unlock()
		w.connect(id, true)
		w.say("%s is on version %s now", id, v)
	case k < 67: // a firewall
		w.mu.Lock()
		n.blocked = !n.blocked
		if n.blocked {
			w.lostLocked(n.lending, false)
		}
		b := n.blocked
		w.mu.Unlock()
		w.say("%s blocked: %v", id, b)
	case k < 72: // pooled loads on this node fail late, or work again
		w.mu.Lock()
		n.late = !n.late
		l := n.late
		w.mu.Unlock()
		w.say("pooled loads on %s fail late: %v", id, l)
	case k < 78:
		quiet := w.quiet()
		w.restartController()
		w.say("the controller restarts")
		quiet("the controller restarted")
	case k < 81: // pooling is switched off, or on again
		w.pooling = !w.pooling
		on := w.pooling
		var mains []string
		w.c.mu.Lock()
		w.c.settings.PoolingEnabled = &on
		for mid, rec := range w.c.nodes {
			if len(rec.Pool) > 0 {
				mains = append(mains, mid)
			}
		}
		w.c.mu.Unlock()
		if !on {
			w.c.disablePooling()
			w.mu.Lock()
			for _, mid := range mains {
				w.wish[mid] = orderWish{} // unloaded, unless the node was offline then
			}
			for h, ws := range w.wish {
				if ws.kind == "lend" {
					w.wish[h] = orderWish{}
				}
			}
			w.mu.Unlock()
		}
		w.say("pooling on: %v", on)
	case k < 83: // a node is removed from the cluster
		w.mu.Lock()
		left := 0
		for _, o := range w.nodes {
			if !o.gone {
				left++
			}
		}
		w.mu.Unlock()
		if left <= 3 {
			return
		}
		code := w.request("DELETE", "/node", map[string]string{"id": id}, "", w.c.handleNodeDelete)
		w.say("%s is removed from the cluster: %d", id, code)
		w.mu.Lock()
		n.gone = true
		w.stopLocked(n)
		delete(w.wish, id)
		for mid, ws := range w.wish {
			if slices.Contains(ws.pool, id) {
				w.wish[mid] = orderWish{} // its pool is smaller now, or no pool
			}
		}
		w.mu.Unlock()
	case k < 93:
		w.pass(20 * time.Second)
	default:
		w.pass(3 * time.Hour)
	}
}

// quiet is for an event that stops no node's program: half of the times it brings the cluster to rest first, and the
// function it returns then fails when a model that answered before the event was taken down because of it.
func (w *orderWorld) quiet() func(what string) {
	if w.rng.Intn(2) == 0 {
		return func(string) {}
	}
	w.settle(4)
	downs, pools := map[string]int{}, map[string][]string{}
	for _, id := range w.ids {
		pools[id] = w.helpersOf(id)
	}
	w.mu.Lock()
	for id, n := range w.nodes {
		downs[id] = n.downs
	}
	w.mu.Unlock()
	w.say("(the cluster is at rest)")
	return func(what string) {
		w.t.Helper()
		w.settle(3)
		// A helper too old to say that its program ran on is taken to have started anew, and its pool is loaded again.
		oldHelper := map[string]bool{}
		for _, id := range w.ids {
			for _, h := range append(w.helpersOf(id), pools[id]...) {
				w.mu.Lock()
				oldHelper[id] = oldHelper[id] || w.nodes[h].old()
				w.mu.Unlock()
			}
		}
		w.mu.Lock()
		var bad []string
		for _, id := range w.ids {
			if n := w.nodes[id]; n.downs != downs[id] && !oldHelper[id] {
				bad = append(bad, id)
			}
		}
		w.mu.Unlock()
		if len(bad) > 0 {
			w.fail("%s, and the model that answered on %v was taken down for it", what, bad)
		}
	}
}

// check looks at the cluster at rest. healed: nothing is wrong with any node any more, so every pool must be up.
func (w *orderWorld) check(healed bool) {
	w.t.Helper()
	w.rest()
	w.left("at the first rest") // before the pool keeper has looked again: it must not be needed for this
	w.settle(4)
	type seen struct{ loads, downs int }
	before := map[string]seen{}
	w.mu.Lock()
	for id, n := range w.nodes {
		before[id] = seen{n.loads, n.downs}
	}
	w.mu.Unlock()
	w.settle(2)
	w.rare()

	c := w.c
	c.mu.Lock()
	type rec struct {
		pool        []string
		prefs       string
		due, gave   bool
		fails       int
		online, has bool
	}
	recs := map[string]rec{}
	lends := map[string]string{}
	var bad []string
	for id, n := range c.nodes {
		r := rec{pool: slices.Clone(n.Pool), due: n.PoolDue, gave: n.PoolGave != nil, fails: c.peekLiveLocked(id).poolFails, online: c.peekLiveLocked(id).conn != nil, has: true}
		if n.LoadPrefs != nil {
			r.prefs = n.LoadPrefs.Name
		}
		recs[id] = r
		for _, h := range n.Pool {
			switch {
			case c.nodes[h] == nil:
				bad = append(bad, fmt.Sprintf("the pool of %s names %s, which is no node any more", id, h))
			case len(c.nodes[h].Pool) > 0:
				bad = append(bad, fmt.Sprintf("%s is a helper of %s and has a pool of its own", h, id))
			case c.nodes[h].LoadPrefs != nil:
				bad = append(bad, fmt.Sprintf("%s is a helper of %s and is to run %s itself", h, id, c.nodes[h].LoadPrefs.Name))
			case lends[h] != "":
				bad = append(bad, fmt.Sprintf("%s is a helper of %s and of %s", h, id, lends[h]))
			}
			lends[h] = id
		}
		if len(n.Pool) == 0 && (n.PoolDue || n.PoolGave != nil || c.peekLiveLocked(id).poolFails > 0 || !c.peekLiveLocked(id).poolNext.IsZero()) {
			bad = append(bad, fmt.Sprintf("%s has no pool, and still notes of one: due %v, gave %v, fails %d", id, n.PoolDue, n.PoolGave != nil, c.peekLiveLocked(id).poolFails))
		}
		if len(n.Pool) > 0 && n.LoadPrefs == nil {
			bad = append(bad, fmt.Sprintf("%s has a pool and no model to load with it", id))
		}
	}
	try := c.poolTry
	pooling := c.poolingOnLocked()
	c.mu.Unlock()
	if try != (poolTry{}) {
		bad = append(bad, fmt.Sprintf("the note that the pool of %s tries a build first was left", try.main))
	}

	w.mu.Lock()
	for _, id := range w.ids {
		n, r := w.nodes[id], recs[id]
		if n.gone || !n.up {
			continue
		}
		answers := n.loaded != "" && n.err == ""
		// A node lends only to a pool that names it.
		if n.lending != "" && lends[id] == "" {
			bad = append(bad, fmt.Sprintf("%s lends its memory, and no pool names it", id))
		}
		// A pool that answers has all its helpers.
		if answers && len(n.peers) > 0 {
			for _, h := range r.pool {
				if hn := w.nodes[h]; !slices.Contains(n.peers, hn.lending) {
					bad = append(bad, fmt.Sprintf("%s answers with a pool that does not use its helper %s", id, h))
				}
			}
			if len(r.pool) != len(n.peers) {
				bad = append(bad, fmt.Sprintf("%s answers with %d helpers, its pool has %d", id, len(n.peers), len(r.pool)))
			}
		}
		// With nothing new, a model that answers is not taken down.
		if n.downs != before[id].downs {
			bad = append(bad, fmt.Sprintf("a model that answered on %s was taken down %d times while nothing changed", id, n.downs-before[id].downs))
		}
		if healed && n.loads != before[id].loads {
			bad = append(bad, fmt.Sprintf("%s was sent %d loads while everything was in order", id, n.loads-before[id].loads))
		}
		// What a person asked for last holds.
		switch ws := w.wish[id]; ws.kind {
		case "unload":
			if n.loaded != "" || r.prefs != "" || len(r.pool) > 0 {
				bad = append(bad, fmt.Sprintf("%s was unloaded by a person and has %q (record: %q with %v)", id, n.loaded, r.prefs, r.pool))
			}
		case "lend":
			if n.loaded != "" {
				bad = append(bad, fmt.Sprintf("%s is a helper and runs %q", id, n.loaded))
			}
		case "load":
			if r.prefs != ws.model || !slices.Equal(r.pool, ws.pool) {
				bad = append(bad, fmt.Sprintf("a person loaded %s with %v on %s; the record says %q with %v", ws.model, ws.pool, id, r.prefs, r.pool))
			}
			before := n.loaded == n.saved && (!ws.known || n.loaded == ws.prev) // what ran before a load that failed
			if answers && n.loaded != ws.model && !before {
				bad = append(bad, fmt.Sprintf("a person loaded %s on %s, and it runs %s", ws.model, id, n.loaded))
			}
			// Only a pool is loaded again by itself; a load without one that failed is shown as failed, and that is all.
			if healed && len(ws.pool) > 0 && pooling && !(n.loaded == ws.model && answers) && !(before && answers && r.gave) {
				bad = append(bad, fmt.Sprintf("everything is in order, and %s does not run %s (it has %q, %q)", id, ws.model, n.loaded, n.err))
			}
		}
		// A deleted model stays deleted.
		for name := range n.disk {
			if w.deleted[id+"/"+name] {
				bad = append(bad, fmt.Sprintf("%s was deleted from %s by a person and is there again", name, id))
			}
		}
	}
	w.mu.Unlock()
	if len(bad) > 0 {
		sort.Strings(bad)
		w.fail("%d rules broken (healed: %v):\n  %s", len(bad), healed, strings.Join(bad, "\n  "))
	}
}

// left fails when a node is without the model it ran before: a pool that was tried in its place and failed must give
// it back, whoever tried it.
func (w *orderWorld) left(when string) {
	w.t.Helper()
	w.mu.Lock()
	var bad []string
	for _, id := range w.ids {
		n := w.nodes[id]
		if n.up && !n.old() && n.saved != "" && n.disk[n.saved] && !(n.loaded != "" && n.err == "") {
			bad = append(bad, fmt.Sprintf("%s ran %s before and is left without a model", id, n.saved))
		}
	}
	w.mu.Unlock()
	if len(bad) > 0 {
		w.fail("%s: %s", when, strings.Join(bad, "; "))
	}
}

// rare fails when a pool that has failed for hours is tried more than once in ten minutes in which nothing happens.
func (w *orderWorld) rare() {
	w.t.Helper()
	tries := map[string]int{}
	for range 40 {
		was := map[string]time.Time{}
		for id, at := range w.last {
			was[id] = at
		}
		w.pass(15 * time.Second)
		for id, at := range w.last {
			if !at.Equal(was[id]) {
				tries[id]++
			}
		}
	}
	w.rest()
	for id, n := range tries {
		if n > 1 {
			w.fail("the pool of %s was tried %d times in ten minutes, after hours of failing", id, n)
		}
	}
	w.left("after the pool keeper's tries")
}

// heal ends everything that is wrong with the nodes.
func (w *orderWorld) heal() {
	w.mu.Lock()
	var down []string
	for _, id := range w.ids {
		n := w.nodes[id]
		n.blocked, n.late = false, false
		if !n.up && !n.gone {
			down = append(down, id)
		}
	}
	w.mu.Unlock()
	for _, id := range down {
		w.connect(id, true)
	}
	on := true
	w.pooling = true
	w.c.mu.Lock()
	w.c.settings.PoolingEnabled = &on
	w.c.mu.Unlock()
	w.say("everything is put in order")
}

func runPoolOrder(t *testing.T, seed int64, events int) {
	w := newOrderWorld(t, seed, "a", "b", "c", "d", "e")
	poolNow = func() time.Time { return time.Now().Add(time.Duration(w.clock.Load())) }
	if seed%2 == 1 {
		w.slow.Store(int64(20 * time.Millisecond))
	}
	w.calm = seed%4 < 2
	w.opening(seed % 6)
	for i := 0; i < events; i++ {
		w.event()
		switch w.rng.Intn(6) {
		case 0:
			w.check(false)
		case 1, 2:
			w.rest()
			w.left("at a rest")
		}
	}
	w.check(false)
	w.heal()
	w.check(true)
}

func TestPoolOrders(t *testing.T) {
	wasAway, wasNow := nodeAwayMax, poolNow
	nodeAwayMax = 150 * time.Millisecond
	t.Cleanup(func() { nodeAwayMax, poolNow = wasAway, wasNow })
	llamaReleases(t, nil, "b200")
	orders, events := 15, 40
	if s := os.Getenv("OUTPOST_POOL_ORDERS"); s != "" {
		if orders, _ = strconv.Atoi(s); orders < 1 {
			t.Fatalf("OUTPOST_POOL_ORDERS=%q is not a number of orders", s)
		}
	}
	seeds := make([]int64, 0, orders)
	if s := os.Getenv("OUTPOST_POOL_SEED"); s != "" {
		seed, _ := strconv.ParseInt(s, 10, 64)
		seeds = append(seeds, seed)
	} else {
		for i := range orders {
			seeds = append(seeds, int64(1000+i))
		}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) { runPoolOrder(t, seed, events) })
	}
}
