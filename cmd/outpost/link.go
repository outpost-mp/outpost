package main

// The connection between a node and the controller over a bad network. A link that is only slow must not be taken for a
// dead one, so both ends go by whether bytes still move, not by whether a whole message arrived; and what a node
// reports exactly once (a job's result, that a model copy ended) must not vanish because the link was down just then.
//
//   - movingConn notes when bytes last came in and went out.
//   - writeMoving writes a message for as long as it takes, and gives up when nothing moves.
//   - The controller says node.alive every few seconds, with the number of the last report it has. The node drops a
//     connection on which nothing arrives any more, and keeps its reports (nodeMail) until the controller has them.
//
// Both ends say in hello and welcome that they know this (linkFeature, Welcome.Mail); with an older one on the
// other side everything works as before.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const linkFeature = "link.mail"

const defaultStuck = 90 * time.Second

var (
	aliveEvery  = heartbeatSeconds * time.Second
	linkDead    = 35 * time.Second      // nothing arrived from the controller for this long: connect again
	writeStuck  = defaultStuck          // not one byte of a message could be written for this long; a dead link is noticed earlier by its silence
	mailMax     = swappableOf(48 << 20) // bytes of reports a node keeps for a controller it cannot reach
	nodeAwayMax = time.Minute           // a node that is back sooner, still running, goes on with what it was doing
)

// movingConn is a network connection that remembers when bytes last moved on it. The times are counted by the program
// (monoNow), not read off the clock: a clock that is set forward must not make a working link look silent, and one
// that is set back must not hide a dead one.
type movingConn struct {
	net.Conn
	in, out atomic.Int64  // monoNow
	busy    atomic.Bool   // whoever reads the connection is handling a message, and reads nothing meanwhile
	free    atomic.Int64  // monoNow when that last ended
	stuck   time.Duration // writeStuck when it was made
}

func newMovingConn(c net.Conn) *movingConn {
	m := &movingConn{Conn: c, stuck: writeStuck}
	now := monoNow()
	m.in.Store(now)
	m.out.Store(now)
	return m
}

// monoTime is the time at a count of monoNow. It can be compared with time.Now() whatever the clock did in between, and
// its date is today's clock less the time that passed: counting on from the date the program started with would show
// and save (LastSeenAt) a wrong day once the clock has been set.
func monoTime(at int64) time.Time { return time.Now().Add(time.Duration(at - monoNow())) }

func (m *movingConn) Read(p []byte) (int, error) {
	k, err := m.Conn.Read(p)
	if k > 0 {
		m.in.Store(monoNow())
	}
	return k, err
}

func (m *movingConn) Write(p []byte) (int, error) {
	k, err := m.Conn.Write(p)
	if k > 0 {
		m.out.Store(monoNow())
	}
	return k, err
}

// lastIn is when bytes last arrived; the zero time on a connection that is not watched (nil).
func (m *movingConn) lastIn() time.Time {
	if m == nil {
		return time.Time{}
	}
	return monoTime(m.in.Load())
}

// handling marks the reader of the connection as busy with a message until reading is called. Bytes are only seen
// to arrive when the reader reads, so the time a message takes to handle says nothing about the link.
func (m *movingConn) handling() {
	if m != nil {
		m.busy.Store(true)
	}
}

// reading ends handling: the reader is about to read again. Silence is counted from here.
func (m *movingConn) reading() {
	if m != nil && m.busy.Load() {
		m.free.Store(monoNow())
		m.busy.Store(false)
	}
}

// movingListener hands out connections that are movingConns.
type movingListener struct{ net.Listener }

func (l movingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return newMovingConn(c), nil
}

type movingKey struct{}

// withMoving is an http.Server's ConnContext: handlers find the connection's movingConn in their context.
func withMoving(ctx context.Context, c net.Conn) context.Context {
	if t, ok := c.(interface{ NetConn() net.Conn }); ok { // *tls.Conn
		c = t.NetConn()
	}
	if m, ok := c.(*movingConn); ok {
		return context.WithValue(ctx, movingKey{}, m)
	}
	return ctx
}

func movingOf(ctx context.Context) *movingConn {
	m, _ := ctx.Value(movingKey{}).(*movingConn)
	return m
}

// writeMoving writes one message. A big one over a slow link may take minutes; it fails when nothing could be written for
// writeStuck. Without m there is no telling, and the whole message has that long.
func writeMoving(conn *websocket.Conn, m *movingConn, b []byte) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	limit, start := defaultStuck, time.Now()
	if m != nil {
		limit = m.stuck
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		wait := limit
		for {
			t := time.NewTimer(wait)
			select {
			case <-stop:
				t.Stop()
				return
			case <-t.C:
			}
			last := start
			if m != nil {
				if out := monoTime(m.out.Load()); out.After(last) {
					last = out
				}
			}
			if wait = limit - time.Since(last); wait <= 0 {
				// The connection closes with this, and the other end only sees it cut: say here why.
				cancel()
				log.Printf("gave up sending a message of %s: nothing of it moved for %s", humanBytes(int64(len(b))), limit)
				return
			}
		}
	}()
	return conn.Write(ctx, websocket.MessageText, b)
}

// ---------- node side ----------

// nodeMail is what the node has reported and the controller has not confirmed yet. Numbers are given out under
// Node.connMu too, so that they are in the order in which the messages are written. mu is never held while something is
// written: the reader of the connection needs it, and would otherwise wait for a slow write and hear nothing.
type nodeMail struct {
	mu    sync.Mutex
	shut  bool // the controller has given this node's jobs up: their reports are not kept until the next welcome
	keep  bool // the controller of the last welcome confirms reports (mu)
	open  bool // this connection has had its welcome (Node.connMu)
	seq   int64
	items []mailItem
	bytes int
}

type mailItem struct {
	seq int64
	typ string
	job string // "" for reports that do not belong to a job
	b   []byte
}

// isMail reports whether a message is one the controller must not miss, and the job it belongs to. Progress is left out:
// the next report replaces it.
func isMail(typ string, body any) (job string, ok bool) {
	switch v := body.(type) {
	case JobResult:
		return v.JobID, typ == "job.result"
	case JobOutput:
		return v.JobID, typ == "job.output"
	case OpStatus:
		return "", v.State != "downloading" || v.BytesDone == 0
	case UpdateStatus:
		return "", v.State != "downloading" || v.BytesDone == 0
	}
	return "", typ == "ws.closed"
}

// add keeps a report until it is confirmed. When there is too much, output goes first: a job's result has the end of it.
// Then results, and last the reports about operations and updates, the oldest first: they are small, but a node can be away for long.
func (m *nodeMail) add(it mailItem) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shut && it.job != "" {
		return
	}
	m.items = append(m.items, it)
	m.bytes += len(it.b)
	for _, typ := range []string{"job.output", "job.result", ""} { // "": whatever is left
		for m.bytes > mailMax.get() {
			i := slices.IndexFunc(m.items, func(x mailItem) bool { return typ == "" || x.typ == typ })
			if i < 0 {
				break
			}
			m.bytes -= len(m.items[i].b)
			m.items = slices.Delete(m.items, i, i+1)
		}
	}
}

func (m *nodeMail) drop(gone func(mailItem) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = slices.DeleteFunc(m.items, func(it mailItem) bool {
		if !gone(it) {
			return false
		}
		m.bytes -= len(it.b)
		return true
	})
	if len(m.items) == 0 {
		m.items = nil // lets go of the memory
	}
}

// finishedJobs are the jobs whose result is waiting here.
func (m *nodeMail) finishedJobs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for _, it := range m.items {
		if it.typ == "job.result" {
			ids = append(ids, it.job)
		}
	}
	return ids
}

// mailConfirmed forgets the reports up to number got: the controller has them.
func (n *Node) mailConfirmed(got int64) {
	n.mail.drop(func(it mailItem) bool { return it.seq <= got })
}

// dropJobMail forgets the reports of one job, or of all jobs ("") when the controller has given them up.
func (n *Node) dropJobMail(job string) {
	if job == "" { // also those of a command that is still ending
		n.mail.mu.Lock()
		n.mail.shut = true
		n.mail.mu.Unlock()
	}
	n.mail.drop(func(it mailItem) bool { return it.job != "" && (job == "" || it.job == job) })
}

// welcomed notes what the controller's welcome says about reports: whether it confirms them, and that jobs' reports
// are kept again. It is called before the first message after the welcome is read, so a job that is dispatched and
// ends at once has its result kept; it takes only mu, which nothing holds while it writes.
func (m *nodeMail) welcomed(keep bool) {
	m.mu.Lock()
	m.keep, m.shut = keep, false
	m.mu.Unlock()
}

func (m *nodeMail) keeps() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keep
}

// openMail runs when the controller has said welcome: everything it does not have yet (reports after number got) is sent, in
// order, before any new report. The reader of the connection must not wait for that, so this runs beside it; heartbeats and
// answers go in between.
func (n *Node) openMail(conn *websocket.Conn, keep bool, got int64) {
	n.mailConfirmed(got)
	for sent := int64(0); n.mailNext(conn, keep, &sent); {
	}
}

// mailNext sends the first waiting report after number sent. When there is none the mail is open, and it returns false;
// so it does when the connection is gone.
func (n *Node) mailNext(conn *websocket.Conn, keep bool, sent *int64) bool {
	n.connMu.Lock()
	defer n.connMu.Unlock()
	if n.conn != conn {
		return false
	}
	n.mail.mu.Lock()
	var next *mailItem
	if i := slices.IndexFunc(n.mail.items, func(it mailItem) bool { return it.seq > *sent }); i >= 0 {
		it := n.mail.items[i]
		next = &it
	}
	n.mail.mu.Unlock()
	if next != nil {
		*sent = next.seq
		if writeMoving(conn, n.link, next.b) != nil {
			conn.CloseNow()
			return false
		}
		return true
	}
	n.mail.open = true
	if !keep {
		n.mail.drop(func(mailItem) bool { return true })
		return false
	}
	if b, err := newEnvelope("node.mail_sent", struct{}{}); err == nil {
		_ = writeMoving(conn, n.link, b)
	}
	return false
}

// heard is when the other side last gave a sign of life. While a message is being written (writing is held for that long),
// bytes that leave count as well: whoever reads the connection may be waiting for the writer. While the reader handles a
// message it reads nothing, so that time is no silence either: it is counted from when the reader reads again.
func (m *movingConn) heard(writing *sync.Mutex) time.Time {
	in := m.lastIn()
	if m == nil {
		return in
	}
	if m.busy.Load() {
		// Unless the busy reader is itself waiting for a writer (some handlers answer at once): a write that is stuck
		// on a dead link must still be noticed, by the bytes that leave.
		if writing.TryLock() {
			writing.Unlock()
			return time.Now()
		}
		return monoTime(m.out.Load())
	}
	if f := m.free.Load(); f != 0 { // the reader has been busy on this connection
		if free := monoTime(f); free.After(in) {
			in = free
		}
	}
	if writing.TryLock() {
		writing.Unlock()
		return in
	}
	if out := monoTime(m.out.Load()); out.After(in) {
		return out
	}
	return in
}

// watchLink closes a connection on which nothing has arrived for dead (linkDead). The controller speaks every aliveEvery, so
// that means the link is gone, and waiting for the system to notice can take many minutes.
func watchLink(ctx context.Context, m *movingConn, writing *sync.Mutex, dead time.Duration, close func()) {
	t := time.NewTicker(dead / 10)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if time.Since(m.heard(writing)) > dead {
				close()
				return
			}
		}
	}
}

// opBegin marks an operation as running here until the returned function is called, so that a controller that lost sight
// of this node can tell a copy that goes on from one that was never asked for.
func (n *Node) opBegin(op, target string) (end func()) {
	k := opKey(op, target)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.opsNow == nil {
		n.opsNow = map[string]int{}
	}
	n.opsNow[k]++
	return func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.opsNow[k]--; n.opsNow[k] <= 0 {
			delete(n.opsNow, k)
		}
	}
}

// oneCopy waits until nothing else copies the same thing to this node, and holds it until the returned function is called. A
// copy outlasts a lost connection, so the controller may ask for one that is still going on; the second then finds the files.
func (n *Node) oneCopy(what string) (end func()) {
	n.copies.mu.Lock()
	t := n.copies.by[what]
	if t == nil {
		if t = new(copyTurn); n.copies.by == nil {
			n.copies.by = map[string]*copyTurn{}
		}
		n.copies.by[what] = t
	}
	t.users++
	n.copies.mu.Unlock()
	t.mu.Lock()
	return func() {
		t.mu.Unlock()
		n.copies.mu.Lock()
		defer n.copies.mu.Unlock()
		if t.users--; t.users == 0 {
			delete(n.copies.by, what) // every file of every job has a name of its own
		}
	}
}

// copyTurns holds one copyTurn for each thing that is being copied, or waited for, right now.
type copyTurns struct {
	mu sync.Mutex
	by map[string]*copyTurn
}

type copyTurn struct {
	mu    sync.Mutex
	users int // the one copying and those waiting; guarded by copyTurns.mu
}

func (n *Node) opsUnderWay() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Sorted(maps.Keys(n.opsNow))
}

// ---------- controller side ----------

// errNodeAway ends a wait for a node that is gone, or was gone too long to go on.
var errNodeAway = errors.New("node went offline")

// opGoesOn are the operations that a node carries on with, and names in its hello (opBegin), when it loses the
// controller. A wait for one of them outlasts a short cut.
var opGoesOn = map[string]bool{"model.push": true, "model.fetch": true, "model.load": true, "runtime": true, "runtime.sd": true, "rpc": true, "model.adopt": true}

// opWatch follows a node through lost connections while something waits for one of its operations.
type opWatch struct {
	node, key, run string
	conn           *nodeConn // when the operation was noted
	away           time.Time // since when it has been gone
}

// watchOpLocked begins where the operation was noted, which is before its request was sent: a node that restarted since
// then has lost the request, and nothing else would end the wait.
func (c *Controller) watchOpLocked(node, op, target string) *opWatch {
	run, conn := c.runOfLocked(node), c.peekLiveLocked(node).conn
	if v := c.peekLiveLocked(node).op; v != nil && v.Op == op && v.Target == target && v.run != "" && v.conn != nil {
		run, conn = v.run, v.conn
	}
	w := &opWatch{node: node, key: opKey(op, target), conn: conn}
	if opGoesOn[op] {
		w.run = run
	}
	return w
}

// goneLocked is the reason not to wait any longer, nil while the operation may still end.
func (c *Controller) goneLocked(w *opWatch, now time.Time) error {
	nc := c.peekLiveLocked(w.node).conn
	switch {
	case nc == nil:
		if w.away.IsZero() {
			w.away = now
		}
		if w.run == "" || now.Sub(w.away) > nodeAwayMax {
			return errNodeAway
		}
		return nil
	case w.run != "" && c.runOfLocked(w.node) != w.run:
		return fmt.Errorf("%w: Outpost restarted there", errNodeAway)
	}
	w.away = time.Time{}
	if n := c.nodes[w.node]; w.run != "" && nc != w.conn && !nc.behind && n != nil && n.Hello != nil && !slices.Contains(n.Hello.Ops, w.key) {
		return fmt.Errorf("%w for a moment and never got this request: try again", errNodeAway)
	}
	return nil
}

// mailBox is the controller's side of one node's reports: the run of the node's program they come from and the number
// of the last one taken. Guarded by c.mu.
type mailBox struct {
	run string
	got int64
}

// openBoxLocked is called for a node's hello and returns the number of the last report taken.
func (c *Controller) openBoxLocked(node string, h *Hello) (got int64) {
	if b := c.peekLiveLocked(node).mail; b == nil || b.run != h.RunID {
		c.liveLocked(node).mail = &mailBox{run: h.RunID}
	}
	return c.peekLiveLocked(node).mail.got
}

// hearLocked counts part of a big message on a slow link as a sign of life: the heartbeats wait behind it.
func (c *Controller) hearLocked(node string, nc *nodeConn) {
	if at := nc.link.heard(&nc.mu); at.After(c.peekLiveLocked(node).lastSeen) {
		c.liveLocked(node).lastSeen = at
	}
}

// takeMail reports whether a numbered report is new. After a lost connection the node sends again what was not confirmed,
// and the old connection may still hold the same reports.
func (c *Controller) takeMail(node, run string, seq int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.takeMailLocked(node, run, seq)
}

// takeMailLocked is takeMail for a caller that acts on the report before it lets go of c.mu (handleNodeMail).
func (c *Controller) takeMailLocked(node, run string, seq int64) bool {
	b := c.peekLiveLocked(node).mail
	if b == nil || b.run != run {
		return true // an earlier run of the node's program: its numbers are its own
	}
	if seq <= b.got {
		return false
	}
	b.got = seq
	return true
}

// keepAlive tells a node at every tick (aliveEvery) that its connection works and which reports have arrived.
func (c *Controller) keepAlive(ctx context.Context, node, run string, nc *nodeConn, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		var got int64
		if b := c.peekLiveLocked(node).mail; b != nil && b.run == run {
			got = b.got
		}
		c.mu.Unlock()
		if !nc.mu.TryLock() {
			continue // a message is on its way, and shows as much
		}
		if b, err := newEnvelope("node.alive", NodeAlive{Got: got}); err == nil {
			_ = nc.writeHeld(b)
		}
		nc.mu.Unlock()
	}
}

// runOfLocked names the run of the node's program that is or was last connected, "" for a node that does not keep its
// reports: such a one has lost them when it lost its connection.
func (c *Controller) runOfLocked(node string) string {
	if b := c.peekLiveLocked(node).mail; b != nil {
		return b.run
	}
	return ""
}

// nodeConnSoon is the node's connection. One that dropped out a moment ago gets nodeAwayMax to come back, and one that is
// back first sends what waited: a report about an earlier request must not pass for the answer to the next.
func (c *Controller) nodeConnSoon(ctx context.Context, node string) (*nodeConn, error) {
	for {
		c.mu.Lock()
		nc, run, seen := c.peekLiveLocked(node).conn, c.runOfLocked(node), c.peekLiveLocked(node).lastSeen
		behind := nc != nil && nc.behind
		c.mu.Unlock()
		if nc != nil && !behind {
			return nc, nil
		}
		if nc == nil && (run == "" || time.Since(seen) > nodeAwayMax) {
			return nil, errNodeAway
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
