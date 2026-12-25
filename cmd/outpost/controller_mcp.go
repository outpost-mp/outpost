package main

// Connectors that are a program (a stdio MCP server from npm or PyPI) running on a node an admin picked. An
// admin pastes the setup text (internal/mcppkg reads it), the node works out which packages it needs, this
// file checks each of them with the registry, and only then is that exact list installed. The program runs in
// a sealed space on the node (node_mcp.go), one per person and connector, and is reached through the usual MCP
// client (mcp_client.go), so tools, cards and Always allow work as for a web connector. It never runs on the
// controller's own machine, and there is no weaker way to run one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"outpost/internal/gate"
	"outpost/internal/mcppkg"
	"outpost/internal/netguard"
)

const (
	mcpPerPerson  = 2
	mcpPing       = 15 * time.Second
	mcpDraftTime  = time.Hour
	mcpMaxDrafts  = 20
	mcpMaxSites   = 20
	mcpMaxFails   = 3
	mcpStartTime  = 40 * time.Second
	mcpNewerEvery = 24 * time.Hour
)

// LocalProgram is the program behind a connector. It is never changed in place: a change is a new one.
type LocalProgram struct {
	Program   *mcppkg.Program   `json:"program"`           // without values of settings
	Secrets   map[string]string `json:"secrets,omitempty"` // setting -> encrypted value
	Node      string            `json:"node"`
	Sites     []MCPSite         `json:"sites,omitempty"`
	Lock      *mcppkg.Lock      `json:"lock"`
	Young     bool              `json:"young,omitempty"` // an admin accepted versions younger than two weeks
	State     string            `json:"state"`           // installing | ready | failed
	Error     string            `json:"error,omitempty"` // why the install failed
	Detail    string            `json:"detail,omitempty"`
	Bytes     int64             `json:"bytes,omitempty"`
	Newer     *mcppkg.Dep       `json:"newer,omitempty"` // a newer version that is old enough
	NewerSeen time.Time         `json:"newer_seen,omitzero"`
	Previous  *LocalProgram     `json:"previous,omitempty"` // what ran before an update that is still being installed
}

const (
	mcpInstalling = "installing"
	mcpReady      = "ready"
	mcpFailed     = "failed"
)

type ctlMCP struct {
	mu       sync.Mutex
	runs     map[string]*ctlRun // by run id
	starting map[string]*sync.Mutex
	waits    map[string]*mcpWait // installs a node works on, by request id
	drafts   map[string]*mcpDraft
	fails    map[string]int    // by connector: programs that ended badly in a row
	last     map[string]string // by connector: why the last one ended, with what it printed
	blocked  map[string]map[string]int
	leaving  map[string]*ctlRun // stopped from here; the node's last word about them, what was blocked, is still to come
	pinging  bool
	fetch    func(ctx context.Context, url string, max int64) ([]byte, error) // tests only: instead of the registries, and with a node on this machine
}

type mcpWait struct {
	node string
	link *nodeConn
	ch   chan MCPInstallStatus
}

// ctlRun is one program running for one person.
type ctlRun struct {
	id, node, conn, uid string
	link                *nodeConn // the connection it was started over: it ends with it
	started             chan struct{}
	startErr            error
	ended               chan struct{}
	end                 MCPExit
	over                bool
	calls               map[string]chan MCPReply
	used                time.Time
}

// mcpDraft is a looked-up program that waits for the admin's yes. What was shown is what gets installed.
type mcpDraft struct {
	uid     string
	at      time.Time
	program *mcppkg.Program // with values
	node    string
	young   bool
	lock    *mcppkg.Lock
	conn    string // the connector to update, or ""
}

func (c *Controller) mcpProgramsOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.MCPPrograms
}

func (c *Controller) mcpProgramRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/mcp/nodes", c.authAdmin(c.handleMCPNodes))
	mux.HandleFunc("POST /api/mcp/look", c.authAdmin(c.handleMCPLook))
	mux.HandleFunc("POST /api/mcp/install", c.authAdmin(c.handleMCPInstall))
	mux.HandleFunc("POST /api/mcp/{id}/stop", c.authAdmin(c.handleMCPStop))
}

// ---- nodes ----

type mcpNodeView struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	About   string   `json:"about"`
	OK      bool     `json:"ok"`
	Why     string   `json:"why,omitempty"`
	Missing []string `json:"missing,omitempty"` // tools it lacks: node, npm, python, uv
}

func (c *Controller) mcpNodes() []mcpNodeView {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []mcpNodeView
	for id, n := range c.nodes {
		h := n.Hello
		if h == nil {
			continue
		}
		v := mcpNodeView{ID: id, Name: displayName(n), About: fmt.Sprintf("%s, %d cores, %d GB", h.OS, h.CPU.Cores, (h.RAMBytes+1<<29)>>30)}
		switch {
		case n.Local || c.mcp.fetch == nil && onThisMachine(n.LastAddr):
			v.Why = "Never on the controller"
		case h.OS != "linux":
			v.Why = "Linux only"
		case c.peekLiveLocked(id).conn == nil:
			v.Why = "Offline"
		case !slices.Contains(h.Features, "mcp.run"):
			v.Why = "Needs a newer Outpost version"
		case !n.ExecEnabled:
			v.Why = "Allow commands is off"
		case h.MCPRun == "":
			v.Why = "Checking, try again in a moment"
		case h.MCPRun != "ok":
			v.Why = mcpCap(cutText(h.MCPRun))
		default:
			v.OK = true
			have := map[string]bool{}
			for _, t := range h.Tools {
				have[t.Name] = true
			}
			for _, t := range []string{"node", "python", "uv"} {
				if !have[t] {
					v.Missing = append(v.Missing, t)
				}
			}
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OK != out[j].OK {
			return out[i].OK
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// onThisMachine reports a node that connected from one of the controller's own addresses. The node checks this
// too; behind a reverse proxy on this machine every node looks like that, and then none can run programs.
func onThisMachine(addr string) bool {
	ap, err := netip.ParseAddrPort(addr)
	return err == nil && (ap.Addr().Unmap().IsLoopback() || slices.Contains(ownAddrs(), ap.Addr().Unmap().WithZone("")))
}

func mcpCap(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (c *Controller) handleMCPNodes(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"on": c.mcpProgramsOn(), "nodes": c.mcpNodes()})
}

func (c *Controller) mcpNodeName(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[id]; n != nil {
		return displayName(n)
	}
	return "a removed node"
}

func (c *Controller) mcpNodeLink(node string) *nodeConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLiveLocked(node).conn
}

// mcpSendTo sends a message to a node that may run programs.
func (c *Controller) mcpSendTo(node, typ string, body any) error {
	c.mu.Lock()
	n, nc, on := c.nodes[node], c.peekLiveLocked(node).conn, c.settings.MCPPrograms
	name := "the node"
	if n != nil {
		name = displayName(n)
	}
	c.mu.Unlock()
	switch {
	case n == nil:
		return errors.New("its node was removed: remove the connector and add it again")
	case n.Local || c.mcp.fetch == nil && onThisMachine(n.LastAddr):
		return errors.New("programs never run on the controller")
	case nc == nil:
		return fmt.Errorf("%s is offline", name)
	case !on && typ != "mcp.stop" && typ != "mcp.keep":
		return errors.New("programs as connectors are switched off")
	}
	return nc.send(typ, body)
}

// ---- from the nodes ----

// mcpFromNode takes a node's mcp.* messages. Only the node a run or an install was given to may speak about it.
func (c *Controller) mcpFromNode(node string, env *Envelope) {
	if nodeBodyTooBig(env.Type, env.Body) {
		log.Printf("node %s: ignoring a %s of %d bytes", node, env.Type, len(env.Body))
		return
	}
	m := &c.mcp
	switch env.Type {
	case "mcp.install_status":
		var s MCPInstallStatus
		if json.Unmarshal(env.Body, &s) != nil {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if w := m.waits[s.ID]; w != nil && w.node == node {
			delete(m.waits, s.ID)
			w.ch <- s
		}
	case "mcp.started":
		var s MCPStarted
		if json.Unmarshal(env.Body, &s) != nil {
			return
		}
		held := s.Error != "" && (s.Busy || c.mcpHeldBack(node)) // no fault of the program
		m.mu.Lock()
		defer m.mu.Unlock()
		if r := m.runs[s.RunID]; r != nil && r.node == node && !isClosed(r.started) {
			if s.Error != "" {
				r.startErr = errors.New(cutText(s.Error))
				m.endLocked(r, MCPExit{Reason: cutText(s.Error), Own: !held})
			}
			close(r.started)
		}
	case "mcp.reply":
		var s MCPReply
		if json.Unmarshal(env.Body, &s) != nil {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if r := m.runs[s.RunID]; r != nil && r.node == node && r.calls[s.CallID] != nil {
			r.calls[s.CallID] <- s
			delete(r.calls, s.CallID)
			r.used = time.Now()
		}
	case "mcp.exit":
		var s MCPExit
		if json.Unmarshal(env.Body, &s) != nil {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if r := m.runs[s.RunID]; r != nil && r.node == node {
			s.Reason = cutText(s.Reason)
			m.endLocked(r, s)
		} else if r := m.leaving[s.RunID]; r != nil && r.node == node {
			delete(m.leaving, s.RunID)
			m.noteBlockedLocked(r.conn, s.Blocked)
		}
	}
}

// mcpHeldBack: the node starts no program at all now (paused, about to restart, Allow commands off, still checking), so
// a start it refused says nothing about the program.
func (c *Controller) mcpHeldBack(node string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, hb := c.nodes[node], c.peekLiveLocked(node).hb
	return n != nil && n.Hello != nil && (hb != nil && hb.Paused || !n.ExecEnabled || n.Hello.MCPRun != "ok" || c.restartingLocked(node, time.Now()))
}

func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// endLocked records the end of a run. Calls in flight fail: whether they did something is not known, so
// nothing sends them again.
func (m *ctlMCP) endLocked(r *ctlRun, x MCPExit) {
	if r.over {
		return
	}
	r.over, r.end = true, x
	delete(m.runs, r.id)
	close(r.ended)
	if x.Own {
		if m.fails == nil {
			m.fails, m.last = map[string]int{}, map[string]string{}
		}
		m.fails[r.conn]++
		m.last[r.conn] = strings.TrimSpace(x.Reason + "\n" + programText(x.Stderr, 4000))
	}
	m.noteBlockedLocked(r.conn, x.Blocked)
}

// noteBlockedLocked keeps the sites a program was refused, for the admin to see.
func (m *ctlMCP) noteBlockedLocked(conn string, names []string) {
	for i, b := range names {
		if i >= 20 {
			break
		}
		if m.blocked == nil {
			m.blocked = map[string]map[string]int{}
		}
		if m.blocked[conn] == nil {
			m.blocked[conn] = map[string]int{}
		}
		if b = cleanText(b, 253); len(m.blocked[conn]) < 50 {
			m.blocked[conn][b]++
		}
	}
}

// programText keeps the end of a program's output, as plain text.
func programText(s string, max int) string {
	if len(s) > max {
		s = s[len(s)-max:]
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			s = rest
		}
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// mcpNodeUp runs after a node connected: nothing it ran before counts any more, and programs that no
// connector uses are deleted.
func (c *Controller) mcpNodeUp(node string, nc *nodeConn, features []string) {
	if !slices.Contains(features, "mcp.run") {
		return
	}
	c.mcpEndNode(node, nil, nc, "its node connected again")
	_ = nc.send("mcp.stop", MCPStop{})
	if locks, known := c.mcpLocks(node); known {
		_ = nc.send("mcp.keep", MCPKeep{Locks: locks})
	}
}

// mcpEndNode ends every run and install of a node that went over a connection which is gone: only that one,
// or with nil any but keep.
func (c *Controller) mcpEndNode(node string, only, keep *nodeConn, why string) {
	m := &c.mcp
	hit := func(n string, l *nodeConn) bool { return n == node && l != keep && (only == nil || l == only) }
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runs {
		if hit(r.node, r.link) {
			m.endLocked(r, MCPExit{Reason: why})
		}
	}
	for id, w := range m.waits {
		if hit(w.node, w.link) {
			delete(m.waits, id)
			w.ch <- MCPInstallStatus{Error: why}
		}
	}
}

// mcpLocks lists the installed programs that connectors use on a node. known is false when the saved list could
// not be read: nothing may be deleted then, because putting the file back would leave connectors without a program.
func (c *Controller) mcpLocks(node string) (locks []string, known bool) {
	out := []string{}
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	c.connLoadLocked()
	for _, x := range c.conn.items {
		for l := x.Local; l != nil; l = l.Previous {
			if l.Node == node && l.Lock != nil {
				out = append(out, l.Lock.ID())
			}
		}
	}
	return out, !c.conn.unread
}

// mcpSwitched runs when the cluster's switch changed. Off stops every program at once.
func (c *Controller) mcpSwitched(on bool) {
	if on {
		return
	}
	m := &c.mcp
	m.mu.Lock()
	nodes := map[string]bool{}
	for _, r := range m.runs {
		nodes[r.node] = true
		m.endLocked(r, MCPExit{Reason: "programs as connectors were switched off"})
	}
	for _, w := range m.waits {
		nodes[w.node] = true
	}
	clear(m.drafts)
	m.mu.Unlock()
	for id := range nodes {
		_ = c.mcpSendTo(id, "mcp.stop", MCPStop{})
	}
}

// ---- runs ----

// mcpRunner carries the MCP client's messages to one person's own copy of a program.
type mcpRunner struct {
	c         *Controller
	conn, uid string
}

// secrets are the program's settings that are logins, as the admin typed them: they are taken out of everything it
// answers. A setting counts when its name says so (TOKEN, API_KEY, PASSWORD) or its value looks like a key; a
// folder, a region or a host name stays, or that word would be cut out of every answer. The version that still runs
// while an update installs is included.
func (t *mcpRunner) secrets() []string {
	x := t.c.connByID(t.conn)
	if x == nil {
		return nil
	}
	var out []string
	for l := x.Local; l != nil; l = l.Previous {
		for name, v := range l.Secrets {
			if s, err := t.c.decrypt(v); err == nil && (secretEnvName(name) || keyLike(name, s)) {
				out = append(out, s)
			}
		}
	}
	return out
}

// send passes one JSON-RPC message on. Only a client's first message starts a program: any other one finds
// none when the program has ended, and the client then begins again.
func (t *mcpRunner) send(ctx context.Context, method string, msg []byte, wantID bool) ([]byte, error) {
	r, err := t.c.mcpRunFor(ctx, t.conn, t.uid, method == "initialize")
	if err != nil {
		return nil, err
	}
	m := &t.c.mcp
	callID, ch := randHex(8), make(chan MCPReply, 1)
	m.mu.Lock()
	if r.over {
		m.mu.Unlock()
		return nil, errMCPSessionGone // not sent yet
	}
	r.used = time.Now()
	r.calls[callID] = ch
	m.mu.Unlock()
	forget := func() {
		m.mu.Lock()
		delete(r.calls, callID)
		m.mu.Unlock()
	}
	if err := t.c.mcpSendTo(r.node, "mcp.call", MCPCall{RunID: r.id, CallID: callID, Msg: msg}); err != nil {
		forget()
		return nil, err
	}
	answer := func(a MCPReply) ([]byte, error) {
		switch {
		case a.Gone:
			return nil, errMCPSessionGone
		case a.Error != "":
			return nil, errors.New(cutText(a.Error))
		}
		if wantID && (method == "tools/list" || method == "tools/call") {
			m.mu.Lock()
			delete(m.fails, t.conn)
			delete(m.last, t.conn)
			m.mu.Unlock()
		}
		return a.Msg, nil
	}
	select {
	case a := <-ch:
		return answer(a)
	case <-ctx.Done():
		forget()
		_ = t.c.mcpSendTo(r.node, "mcp.call", MCPCall{RunID: r.id, CallID: callID, Cancel: true})
		return nil, errors.New("the program did not answer in time")
	case <-r.ended:
		select {
		case a := <-ch:
			return answer(a)
		default:
		}
		return nil, fmt.Errorf("the program ended: %s", firstNonEmpty(r.end.Reason, "it was stopped"))
	}
}

// reset stops the person's copy.
func (t *mcpRunner) reset() {
	t.c.mcp.mu.Lock()
	var run *ctlRun
	for _, r := range t.c.mcp.runs {
		if r.conn == t.conn && r.uid == t.uid {
			run = r
		}
	}
	t.c.mcp.mu.Unlock()
	if run != nil {
		t.c.mcpStopRun(run, "")
	}
}

// mcpRunFor finds the person's run of a connector, or starts one.
func (c *Controller) mcpRunFor(ctx context.Context, conn, uid string, start bool) (*ctlRun, error) {
	m := &c.mcp
	key := conn + "/" + uid
	m.mu.Lock()
	if m.starting == nil {
		m.starting, m.runs = map[string]*sync.Mutex{}, map[string]*ctlRun{}
	}
	if m.starting[key] == nil {
		m.starting[key] = &sync.Mutex{}
	}
	one := m.starting[key]
	m.mu.Unlock()
	one.Lock()
	defer one.Unlock()
	m.mu.Lock()
	for _, r := range m.runs {
		if r.conn == conn && r.uid == uid {
			m.mu.Unlock()
			return r, nil
		}
	}
	fails, last := m.fails[conn], m.last[conn]
	m.mu.Unlock()
	if !start {
		return nil, errMCPSessionGone
	}
	x := c.connByID(conn)
	if x == nil || x.Local == nil {
		return nil, errors.New(gone("connector"))
	}
	l := x.Local
	if l.State != mcpReady && l.Previous != nil {
		l = l.Previous // keeps working while an update installs
	}
	switch {
	case !c.mcpProgramsOn():
		return nil, errors.New("programs as connectors are switched off")
	case l.State == mcpInstalling:
		return nil, errors.New("it is still being installed")
	case l.State != mcpReady:
		return nil, errors.New("it is not installed: open it in Settings, Connectors")
	case fails >= mcpMaxFails:
		first, _, _ := strings.Cut(last, "\n")
		return nil, fmt.Errorf("the program failed %d times in a row and stays stopped (%s): an admin can try it again with Refresh tools", fails, first)
	}
	q := MCPStart{RunID: randHex(12), Lock: l.Lock.ID(), Args: l.Program.Args, Env: map[string]string{}, Sites: l.Sites, Never: c.clusterAddrs()}
	for k, v := range l.Secrets {
		s, err := c.decrypt(v)
		if err != nil {
			return nil, fmt.Errorf("the saved value of %s cannot be read: enter it again", k)
		}
		q.Env[k] = s
	}
	if err := c.mcpMakeRoom(ctx, uid, l.Node); err != nil {
		return nil, err
	}
	r := &ctlRun{id: q.RunID, node: l.Node, link: c.mcpNodeLink(l.Node), conn: conn, uid: uid, started: make(chan struct{}), ended: make(chan struct{}), calls: map[string]chan MCPReply{}, used: time.Now()}
	m.mu.Lock()
	m.runs[r.id] = r
	ping := !m.pinging
	m.pinging = true
	m.mu.Unlock()
	if ping {
		go c.mcpPingLoop()
	}
	if err := c.mcpSendTo(l.Node, "mcp.start", q); err != nil {
		m.mu.Lock()
		m.endLocked(r, MCPExit{Reason: err.Error()})
		m.mu.Unlock()
		return nil, err
	}
	why := error(nil)
	select {
	case <-r.started:
		if r.startErr == nil {
			go c.mcpLookForNewer(conn)
			return r, nil
		}
		why = r.startErr
	case <-r.ended:
		why = errors.New(firstNonEmpty(r.end.Reason, "it was stopped"))
	case <-ctx.Done():
		why = ctx.Err()
	case <-time.After(mcpStartTime):
		why = errors.New("the node did not start it in time")
	}
	c.mcpStopRun(r, why.Error())
	return nil, fmt.Errorf("the program did not start: %w", why)
}

// mcpMakeRoom keeps to the limits per person and per node by stopping the program that was idle longest.
func (c *Controller) mcpMakeRoom(_ context.Context, uid, node string) error {
	m := &c.mcp
	for range mcpMaxRuns {
		m.mu.Lock()
		mine, there := 0, 0
		var oldMine, oldThere *ctlRun
		pick := func(old *ctlRun, r *ctlRun) *ctlRun {
			if len(r.calls) == 0 && isClosed(r.started) && (old == nil || r.used.Before(old.used)) {
				return r
			}
			return old
		}
		for _, r := range m.runs {
			if r.uid == uid {
				mine++
				oldMine = pick(oldMine, r)
			}
			if r.node == node {
				there++
				oldThere = pick(oldThere, r)
			}
		}
		m.mu.Unlock()
		var out *ctlRun
		switch {
		case mine >= mcpPerPerson:
			out = oldMine
		case there >= mcpMaxRuns:
			out = oldThere
		default:
			return nil
		}
		if out == nil {
			return errors.New("the programs that already run are all busy: try again in a moment")
		}
		c.mcpStopRun(out, "")
	}
	return errors.New("the programs that already run are all busy: try again in a moment")
}

func (c *Controller) mcpStopRun(r *ctlRun, why string) {
	m := &c.mcp
	m.mu.Lock()
	if !r.over {
		if m.leaving == nil {
			m.leaving = map[string]*ctlRun{}
		}
		m.leaving[r.id] = r
		time.AfterFunc(time.Minute, func() {
			m.mu.Lock()
			delete(m.leaving, r.id)
			m.mu.Unlock()
		})
	}
	m.mu.Unlock()
	_ = c.mcpSendTo(r.node, "mcp.stop", MCPStop{RunID: r.id})
	m.mu.Lock()
	defer m.mu.Unlock()
	m.endLocked(r, MCPExit{Reason: why})
}

// mcpStopConn stops every copy of a connector's program.
func (c *Controller) mcpStopConn(conn string) {
	c.mcp.mu.Lock()
	var rs []*ctlRun
	for _, r := range c.mcp.runs {
		if r.conn == conn {
			rs = append(rs, r)
		}
	}
	c.mcp.mu.Unlock()
	for _, r := range rs {
		c.mcpStopRun(r, "")
	}
}

// mcpGone drops what is remembered about a removed connector.
func (c *Controller) mcpGone(conn string) {
	c.mcpStopConn(conn)
	c.mcpForgive(conn)
	m := &c.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.blocked, conn)
	maps.DeleteFunc(m.leaving, func(_ string, r *ctlRun) bool { return r.conn == conn })
}

// mcpForgive lets a connector that failed too often start again.
func (c *Controller) mcpForgive(conn string) {
	c.mcp.mu.Lock()
	delete(c.mcp.fails, conn)
	delete(c.mcp.last, conn)
	c.mcp.mu.Unlock()
}

// mcpPingLoop tells the nodes that run something that the controller is still there.
func (c *Controller) mcpPingLoop() {
	for {
		time.Sleep(mcpPing)
		c.mcp.mu.Lock()
		nodes := map[string]bool{}
		for _, r := range c.mcp.runs {
			nodes[r.node] = true
		}
		if len(nodes) == 0 {
			c.mcp.pinging = false
			c.mcp.mu.Unlock()
			return
		}
		c.mcp.mu.Unlock()
		for id := range nodes {
			go func() { _ = c.mcpSendTo(id, "mcp.alive", struct{}{}) }()
		}
	}
}

// clusterAddrs are the addresses of the controller and the nodes: no program may reach them, whatever its list says.
func (c *Controller) clusterAddrs() []netip.Addr {
	out := ownAddrs()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.nodes {
		if ap, err := netip.ParseAddrPort(n.LastAddr); err == nil {
			out = append(out, ap.Addr().Unmap().WithZone(""))
		}
	}
	return out
}

// ---- look up and install ----

// fetchRegistry gets an address of npm or PyPI. It never follows a redirect to another host.
func fetchRegistry(ctx context.Context, addr string, max int64) ([]byte, error) {
	u, err := url.Parse(addr)
	if err != nil || u.Scheme != "https" || u.Host != "registry.npmjs.org" && u.Host != "pypi.org" {
		return nil, errors.New("not a registry address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Outpost/"+Version)
	req.Header.Set("Accept", "application/json")
	cl := &http.Client{Timeout: time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || r.URL.Scheme != "https" || r.URL.Host != u.Host {
			return errors.New("the registry sent the request elsewhere")
		}
		return nil
	}}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %s", u.Host, httpSays(resp.StatusCode))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("%s sent more than expected", u.Host)
	}
	return b, err
}

func (c *Controller) mcpChecker(young bool) *mcppkg.Checker {
	f := c.mcp.fetch
	if f == nil {
		f = fetchRegistry
	}
	return &mcppkg.Checker{Fetch: f, Now: time.Now, Young: young}
}

// mcpAskNode hands an install request to a node and waits for its answer.
func (c *Controller) mcpAskNode(ctx context.Context, node string, q MCPInstall) (MCPInstallStatus, error) {
	q.ID = randHex(12)
	p := *q.Program
	p.Env = nil
	q.Program = &p
	w := &mcpWait{node: node, link: c.mcpNodeLink(node), ch: make(chan MCPInstallStatus, 1)}
	m := &c.mcp
	m.mu.Lock()
	if m.waits == nil {
		m.waits = map[string]*mcpWait{}
	}
	m.waits[q.ID] = w
	m.mu.Unlock()
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("mcpAskNode", p)()
		}

		m.mu.Lock()
		delete(m.waits, q.ID)
		m.mu.Unlock()
	}()
	if err := c.mcpSendTo(node, "mcp.install", q); err != nil {
		return MCPInstallStatus{}, err
	}
	select {
	case s := <-w.ch:
		s.Detail = programText(s.Detail, 4000)
		if s.Error != "" {
			return s, errors.New(cutText(s.Error))
		}
		return s, nil
	case <-ctx.Done():
		return MCPInstallStatus{}, errors.New("the node did not answer in time")
	}
}

type mcpLookView struct {
	Draft    string       `json:"draft"`
	Name     string       `json:"name"`
	Registry string       `json:"registry"`
	Main     mcppkg.Dep   `json:"main"`
	Age      int          `json:"age_days"`
	Deps     int          `json:"deps"`
	Scripts  int          `json:"scripts"` // packages with an install script, which is never run
	Runs     string       `json:"runs"`
	Runtime  string       `json:"runtime"`
	Node     string       `json:"node"`
	Young    bool         `json:"young"`
	Newest   *mcppkg.Dep  `json:"newest,omitempty"` // set when the newest version is another one
	Env      []mcpEnvView `json:"env"`
	Sites    []MCPSite    `json:"sites"`
	Conn     string       `json:"connector,omitempty"`
	Now      string       `json:"now,omitempty"` // for an update: the version that is installed
}

type mcpEnvView struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
}

// handleMCPLook reads a setup text (or takes up an earlier draft or an installed connector) and finds out what
// exactly would be installed. No code of the package runs.
func (c *Controller) handleMCPLook(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text      string `json:"text"`
		Draft     string `json:"draft"`
		Connector string `json:"connector"`
		Node      string `json:"node"`
		Young     bool   `json:"young"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	bad := func(code int, err error, detail string) {
		writeJSON(w, code, map[string]string{"error": err.Error(), "detail": detail})
	}
	if !c.mcpProgramsOn() {
		bad(400, errors.New("switch on Allow programs as connectors first"), "")
		return
	}
	if netguard.On() {
		bad(400, errors.New("local-only mode is on, so npm and PyPI cannot be asked"), "")
		return
	}
	me := c.me(r)
	d := &mcpDraft{uid: me.ID, young: req.Young}
	var old *LocalProgram
	switch {
	case req.Draft != "":
		o := c.mcpDraftOf(req.Draft, me.ID)
		if o == nil {
			bad(410, errors.New("that was looked up too long ago: start again"), "")
			return
		}
		cp := *o
		d = &cp
		d.young = req.Young
	case req.Connector != "":
		x := c.connByID(req.Connector)
		if x == nil || x.Local == nil {
			bad(404, errors.New(gone("connector")), "")
			return
		}
		p := *x.Local.Program
		if x.Local.State == mcpReady {
			p.Version = "" // the newest one that is old enough
		}
		d.program, d.node, d.conn = &p, x.Local.Node, x.ID
	default:
		p, err := mcppkg.Parse(req.Text)
		if err != nil {
			bad(400, err, "")
			return
		}
		d.program = p
	}
	if d.conn != "" {
		if x := c.connByID(d.conn); x != nil {
			old = x.Local
		}
	}
	nodes := c.mcpNodes()
	if req.Node != "" {
		d.node = req.Node
	}
	i := slices.IndexFunc(nodes, func(n mcpNodeView) bool { return n.ID == d.node || d.node == "" && n.OK })
	if i < 0 || !nodes[i].OK {
		if d.node == "" {
			bad(409, errors.New("no node can run programs yet"), "")
		} else {
			why := "it was removed"
			if i >= 0 {
				why = nodes[i].Why
			}
			bad(409, fmt.Errorf("this node cannot run it: %s", why), "")
		}
		return
	}
	d.node = nodes[i].ID
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	before := time.Now().Add(-mcppkg.MinAge)
	if d.young {
		before = time.Now()
	}
	st, err := c.mcpAskNode(ctx, d.node, MCPInstall{Program: d.program, Before: before})
	if err != nil {
		writeJSON(w, 422, map[string]string{"error": err.Error(), "detail": st.Detail, "tool": installableTools[st.Tool], "tool_id": st.Tool, "node": d.node})
		return
	}
	ck := c.mcpChecker(d.young)
	check := ck.NPM
	if d.program.Registry == mcppkg.PyPI {
		check = ck.PyPI
	}
	if d.lock, err = check(ctx, d.program, cleanText(st.Runtime, 80), st.File); err != nil {
		bad(422, err, "")
		return
	}
	v := mcpLookView{Draft: c.mcpKeepDraft(d), Name: firstNonEmpty(d.program.Label, d.program.Package), Registry: d.lock.Registry, Main: d.lock.Main,
		Age: int(time.Since(d.lock.Main.Published).Hours() / 24), Deps: len(d.lock.Deps), Runs: mcpRuns(d.program, d.lock), Runtime: d.lock.Runtime, Node: d.node, Young: d.young,
		Env: []mcpEnvView{}, Sites: []MCPSite{}, Conn: d.conn}
	for _, e := range append([]mcppkg.Dep{d.lock.Main}, d.lock.Deps...) {
		if e.Scripts {
			v.Scripts++
		}
	}
	for _, e := range d.program.Env {
		v.Env = append(v.Env, mcpEnvView{e.Name, e.Value != "" || old != nil && old.Secrets[e.Name] != ""})
	}
	if old != nil {
		x := c.connByID(d.conn)
		if x == nil { // removed while the node and the registry were asked, which can take minutes
			bad(404, errors.New(gone("connector")), "")
			return
		}
		v.Name = x.Name
		if now := old; now.State == mcpReady || now.Previous != nil { // otherwise nothing is installed yet
			if now.State != mcpReady {
				now = now.Previous
			}
			v.Now = now.Lock.Main.Version
		}
		v.Sites = append(v.Sites, old.Sites...)
	}
	if n, err := ck.Newest(ctx, d.program.Registry, d.program.Package); err == nil && n.Version != v.Main.Version && d.program.Version == "" {
		v.Newest = &n
	}
	writeJSON(w, 200, v)
}

// mcpRuns is the command as a person would write it, for the review.
func mcpRuns(p *mcppkg.Program, l *mcppkg.Lock) string {
	words := []string{"node", l.Start}
	if l.Registry == mcppkg.PyPI {
		words = []string{"python3", firstNonEmpty(p.Command, p.Package)}
	}
	for _, a := range p.Args {
		if strings.ContainsAny(a, " \t\"'") || a == "" {
			b, _ := json.Marshal(a)
			a = string(b)
		}
		words = append(words, a)
	}
	return strings.Join(words, " ")
}

func (c *Controller) mcpKeepDraft(d *mcpDraft) string {
	m := &c.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.drafts == nil {
		m.drafts = map[string]*mcpDraft{}
	}
	d.at = time.Now()
	oldest := ""
	for id, o := range m.drafts {
		if time.Since(o.at) > mcpDraftTime {
			delete(m.drafts, id)
		} else if oldest == "" || o.at.Before(m.drafts[oldest].at) {
			oldest = id
		}
	}
	if len(m.drafts) >= mcpMaxDrafts {
		delete(m.drafts, oldest)
	}
	id := randHex(12)
	m.drafts[id] = d
	return id
}

func (c *Controller) mcpDraftOf(id, uid string) *mcpDraft {
	c.mcp.mu.Lock()
	defer c.mcp.mu.Unlock()
	if d := c.mcp.drafts[id]; d != nil && d.uid == uid && time.Since(d.at) < mcpDraftTime {
		return d
	}
	return nil
}

var mcpHostRE = regexp.MustCompile(`^([a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?\.)*[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$`)

// errMCPInside asks the admin to confirm a site in their own network.
type errMCPInside struct {
	Host  string       `json:"host"`
	Port  uint16       `json:"port"`
	Addrs []netip.Addr `json:"addrs"`
}

func (e *errMCPInside) Error() string {
	return e.Host + " is in your own network: confirm that the program may reach it"
}

// mcpCheckSites reads the sites an admin allows. An address in the owner's own network must have been
// confirmed as that address, and stays pinned to it.
func (c *Controller) mcpCheckSites(ctx context.Context, in []MCPSite) ([]MCPSite, error) {
	if len(in) > mcpMaxSites {
		return nil, fmt.Errorf("at most %d sites", mcpMaxSites)
	}
	cluster := c.clusterAddrs()
	var out []MCPSite
	seen := map[string]bool{}
	for _, s := range in {
		s.Host = strings.ToLower(strings.TrimSpace(s.Host))
		if s.Port == 0 {
			s.Port = 443
		}
		var addrs []netip.Addr
		if a, err := netip.ParseAddr(strings.Trim(s.Host, "[]")); err == nil {
			a = a.Unmap()
			if a.Zone() != "" || a.IsLoopback() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
				return nil, fmt.Errorf("%s cannot be allowed", s.Host)
			}
			s.Host, addrs = a.String(), []netip.Addr{a}
		} else {
			if len(s.Host) > 253 || !mcpHostRE.MatchString(s.Host) || !strings.Contains(s.Host, ".") {
				return nil, fmt.Errorf("%q is not a site: write its name only, like api.example.com", cleanText(s.Host, 80))
			}
			if last := s.Host[strings.LastIndexByte(s.Host, '.')+1:]; strings.Trim(last, "0123456789") == "" {
				return nil, fmt.Errorf("%q is not a site: write its name only, like api.example.com", cleanText(s.Host, 80))
			}
			lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			addrs, _ = net.DefaultResolver.LookupNetIP(lctx, "ip", s.Host) // unknown here is fine: the node looks it up again
			cancel()
		}
		var inside []netip.Addr
		for _, a := range addrs {
			a = a.Unmap()
			if slices.Contains(cluster, a) || a.IsLoopback() {
				return nil, fmt.Errorf("%s is a machine of this cluster, which programs may never reach", s.Host)
			}
			if gate.IsInside(a, nil) {
				inside = append(inside, a)
			}
		}
		for _, a := range inside {
			if !slices.Contains(s.Inside, a) {
				return nil, &errMCPInside{Host: s.Host, Port: s.Port, Addrs: inside}
			}
		}
		if len(addrs) > 0 {
			s.Inside = inside // only what it is now, not what else the request said
		} else if len(s.Inside) > 0 {
			return nil, fmt.Errorf("%s cannot be found right now", s.Host)
		}
		key := net.JoinHostPort(s.Host, fmt.Sprint(s.Port))
		if !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	return out, nil
}

func writeSiteErr(w http.ResponseWriter, err error) {
	var in *errMCPInside
	if errors.As(err, &in) {
		writeJSON(w, 409, map[string]any{"error": err.Error(), "inside": in})
		return
	}
	writeJSON(w, 400, map[string]string{"error": err.Error()})
}

// mcpSecrets encrypts values. A setting with no new value keeps the one it had.
func (c *Controller) mcpSecrets(p *mcppkg.Program, typed, had map[string]string) (map[string]string, error) {
	out := map[string]string{}
	full := *p
	full.Env = nil
	for _, e := range p.Env {
		v := e.Value
		if t, ok := typed[e.Name]; ok && t != "" {
			v = t
		}
		if v == "" {
			if had[e.Name] == "" {
				return nil, fmt.Errorf("enter a value for %s", e.Name)
			}
			out[e.Name] = had[e.Name]
			continue
		}
		full.Env = append(full.Env, mcppkg.EnvVar{Name: e.Name, Value: v})
		enc, err := c.encrypt(v)
		if err != nil {
			return nil, err
		}
		out[e.Name] = enc
	}
	return out, full.Check()
}

// handleMCPInstall installs exactly what a look-up showed.
func (c *Controller) handleMCPInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Draft string            `json:"draft"`
		Name  string            `json:"name"`
		Sites []MCPSite         `json:"sites"`
		Env   map[string]string `json:"env"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	bad := func(code int, msg string) { writeJSON(w, code, map[string]string{"error": msg}) }
	if !c.mcpProgramsOn() {
		bad(400, "switch on Allow programs as connectors first")
		return
	}
	if netguard.On() {
		bad(400, "local-only mode is on, so nothing can be installed")
		return
	}
	d := c.mcpDraftOf(req.Draft, c.me(r).ID)
	if d == nil {
		bad(410, "that was looked up too long ago: start again")
		return
	}
	sites, err := c.mcpCheckSites(r.Context(), req.Sites)
	if err != nil {
		writeSiteErr(w, err)
		return
	}
	var had map[string]string
	var old *LocalProgram
	if d.conn != "" {
		x := c.connByID(d.conn)
		if x == nil || x.Local == nil {
			bad(404, gone("connector"))
			return
		}
		if x.Local.State == mcpInstalling {
			bad(409, "it is being installed right now")
			return
		}
		old, had = x.Local, x.Local.Secrets
	}
	secrets, err := c.mcpSecrets(d.program, req.Env, had)
	if err != nil {
		bad(400, err.Error())
		return
	}
	p := *d.program
	p.Env = nil
	for _, e := range d.program.Env {
		p.Env = append(p.Env, mcppkg.EnvVar{Name: e.Name})
	}
	l := &LocalProgram{Program: &p, Secrets: secrets, Node: d.node, Sites: sites, Lock: d.lock, Young: d.young, State: mcpInstalling}
	if old != nil {
		if old.State != mcpReady {
			old = old.Previous
		}
		if old != nil {
			cp := *old
			cp.Previous = nil
			l.Previous = &cp
		}
	}
	name := cleanText(strings.TrimSpace(req.Name), 60)
	if name == "" {
		bad(400, "give the connector a name")
		return
	}
	c.mcp.mu.Lock()
	first := c.mcp.drafts[req.Draft] == d
	delete(c.mcp.drafts, req.Draft)
	c.mcp.mu.Unlock()
	if !first { // a double click
		bad(410, "it is being installed already")
		return
	}
	id := d.conn
	c.conn.mu.Lock()
	c.connLoadLocked()
	undo := func() {}
	if id == "" {
		if len(c.conn.items) >= maxConnectors {
			c.conn.mu.Unlock()
			bad(400, fmt.Sprintf("at most %d connectors", maxConnectors))
			return
		}
		id = newID("conn")
		c.conn.items = append(c.conn.items, &Connector{ID: id, Name: name, Local: l})
		undo = func() { c.conn.items = c.conn.items[:len(c.conn.items)-1] }
	} else {
		for _, x := range c.conn.items {
			if x.ID == id {
				was, called := x.Local, x.Name
				x.Local, x.Name = l, name
				undo = func() { x.Local, x.Name = was, called }
			}
		}
	}
	err = c.connSaveLocked()
	if err != nil {
		undo() // nothing installs it, so it must not stay "being installed", which refuses every later try
	}
	c.conn.mu.Unlock()
	if err != nil {
		c.mcp.mu.Lock()
		c.mcp.drafts[req.Draft] = d // the same click can be tried again
		c.mcp.mu.Unlock()
		bad(500, err.Error())
		return
	}
	c.audit(r, "connector.program_install", fmt.Sprintf("%s: %s %s from %s on %s", name, d.lock.Main.Name, d.lock.Main.Version, d.lock.Registry, c.mcpNodeName(d.node)))
	go c.mcpDoInstall(id, c.me(r).ID, l)
	c.writeConn(w, id)
}

// mcpDoInstall lets the node install a checked list, then starts the program once to read its tools.
func (c *Controller) mcpDoInstall(id, uid string, l *LocalProgram) {
	ctx, cancel := context.WithTimeout(context.Background(), mcpInstallTime+2*time.Minute)
	defer cancel()
	st, err := c.mcpAskNode(ctx, l.Node, MCPInstall{Program: l.Program, Before: time.Now(), Lock: l.Lock})
	done := *l
	if err != nil {
		done.State, done.Error, done.Detail = mcpFailed, err.Error(), st.Detail
	} else {
		done.State, done.Bytes = mcpReady, max(st.Bytes, 0)
		done.Previous = nil
	}
	current := false
	c.conn.mu.Lock()
	for _, x := range c.conn.items {
		if x.ID == id && x.Local == l { // not removed or replaced meanwhile
			current = true
			if err != nil && l.Previous != nil { // the old version goes on
				back := *l.Previous
				back.Error, back.Detail = "The update was not installed: "+err.Error(), st.Detail
				x.Local = &back
			} else {
				x.Local = &done
			}
			if err == nil {
				x.Policies, x.Changed = nil, nil // another program: every tool asks again
			}
		}
	}
	_ = c.connSaveLocked()
	c.conn.mu.Unlock()
	if current && err == nil {
		c.mcpStopConn(id) // copies of the version before
		c.mcpForgive(id)
		c.refreshConnectorAs(ctx, id, uid)
	}
	c.mcpTidyNode(l.Node)
	if l.Previous != nil && l.Previous.Node != l.Node {
		c.mcpTidyNode(l.Previous.Node)
	}
}

// mcpTidyNode lets a node delete programs that are no longer used.
func (c *Controller) mcpTidyNode(node string) {
	if locks, known := c.mcpLocks(node); known {
		_ = c.mcpSendTo(node, "mcp.keep", MCPKeep{Locks: locks})
	}
}

func (c *Controller) handleMCPStop(w http.ResponseWriter, r *http.Request) {
	x := c.connByID(r.PathValue("id"))
	if x == nil || x.Local == nil {
		writeJSON(w, 404, map[string]string{"error": gone("connector")})
		return
	}
	c.mcpStopConn(x.ID)
	c.audit(r, "connector.program_stop", x.Name)
	writeJSON(w, 200, c.connView(x))
}

// mcpEdit changes the sites and settings of an installed program. Running copies stop: they have the old ones.
type mcpEdit struct {
	Sites *[]MCPSite        `json:"sites"`
	Env   map[string]string `json:"env"`
}

func (c *Controller) mcpApplyEdit(ctx context.Context, l *LocalProgram, e mcpEdit) (*LocalProgram, error) {
	cp := *l
	if e.Sites != nil {
		s, err := c.mcpCheckSites(ctx, *e.Sites)
		if err != nil {
			return nil, err
		}
		cp.Sites = s
	}
	if len(e.Env) > 0 {
		for k := range e.Env {
			if !slices.ContainsFunc(l.Program.Env, func(v mcppkg.EnvVar) bool { return v.Name == k }) {
				return nil, fmt.Errorf("it has no setting %s", cleanText(k, 60))
			}
		}
		s, err := c.mcpSecrets(l.Program, e.Env, l.Secrets)
		if err != nil {
			return nil, err
		}
		cp.Secrets = s
	}
	return &cp, nil
}

// mcpLookForNewer notes, at most once a day, that a newer version has been out for two weeks.
func (c *Controller) mcpLookForNewer(conn string) {
	x := c.connByID(conn)
	if x == nil || x.Local == nil || x.Local.State != mcpReady || netguard.On() || !isDue(x.Local.NewerSeen, time.Now(), mcpNewerEvery) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	d, err := c.mcpChecker(false).NewestOld(ctx, x.Local.Program.Registry, x.Local.Program.Package)
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	for _, y := range c.conn.items {
		if y.ID == conn && y.Local == x.Local {
			cp := *y.Local
			cp.NewerSeen = time.Now()
			if err == nil {
				cp.Newer = nil
				if d.Version != cp.Lock.Main.Version && d.Published.After(cp.Lock.Main.Published) && time.Since(d.Published) > mcppkg.MinAge {
					cp.Newer = &d
				}
			}
			y.Local = &cp
			_ = c.connSaveLocked()
		}
	}
}

// ---- what the browser sees ----

type localView struct {
	Registry string       `json:"registry"`
	Package  string       `json:"package"`
	Version  string       `json:"version"`
	Runs     string       `json:"runs"`
	Node     string       `json:"node"`
	NodeName string       `json:"node_name"`
	State    string       `json:"state"` // installing | failed | running | stopped | gave_up
	Error    string       `json:"error,omitempty"`
	Detail   string       `json:"detail,omitempty"`
	Bytes    int64        `json:"bytes,omitempty"`
	People   int          `json:"people"`
	Sites    []MCPSite    `json:"sites"`
	Env      []mcpEnvView `json:"env"`
	Blocked  []string     `json:"blocked,omitempty"`
	Newer    *mcppkg.Dep  `json:"newer,omitempty"`
	NewerAge int          `json:"newer_days,omitempty"`
}

// connView is viewOf with what is known about a program right now.
func (c *Controller) connView(x *Connector) connectorView {
	v := viewOf(x)
	l := x.Local
	if l == nil {
		return v
	}
	o := &localView{Registry: l.Lock.Registry, Package: l.Lock.Main.Name, Version: l.Lock.Main.Version, Runs: mcpRuns(l.Program, l.Lock), Node: l.Node, NodeName: c.mcpNodeName(l.Node),
		State: l.State, Error: l.Error, Detail: l.Detail, Bytes: l.Bytes, Sites: append([]MCPSite{}, l.Sites...), Env: []mcpEnvView{}, Newer: l.Newer}
	if l.Newer != nil {
		o.NewerAge = int(time.Since(l.Newer.Published).Hours() / 24)
	}
	for _, e := range l.Program.Env {
		o.Env = append(o.Env, mcpEnvView{e.Name, l.Secrets[e.Name] != ""})
	}
	m := &c.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.runs {
		if r.conn == x.ID {
			o.People++
		}
	}
	for b := range m.blocked[x.ID] {
		o.Blocked = append(o.Blocked, b)
	}
	sort.Strings(o.Blocked)
	if l.State == mcpReady {
		o.State = "stopped"
		if o.People > 0 {
			o.State = "running"
		}
		if m.last[x.ID] != "" {
			o.Error, o.Detail, _ = strings.Cut(m.last[x.ID], "\n")
		}
		if m.fails[x.ID] >= mcpMaxFails {
			o.State = "gave_up"
		}
	}
	v.Local = o
	return v
}

// mcpReach says where a program runs and what it can reach, for the card in a chat.
func (c *Controller) mcpReach(l *LocalProgram) string {
	var s []string
	for _, x := range l.Sites {
		h := x.Host
		if x.Port != 443 {
			h = net.JoinHostPort(h, fmt.Sprint(x.Port))
		}
		s = append(s, h)
	}
	where := "This program runs on " + c.mcpNodeName(l.Node)
	switch {
	case len(s) == 0:
		return where + " and can reach no site."
	case len(s) > 4:
		s = append(s[:3], fmt.Sprintf("%d more sites", len(s)-3))
	}
	list := s[0]
	if len(s) > 1 {
		list = strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
	}
	return where + " and can reach " + list + ". It can change things there."
}
