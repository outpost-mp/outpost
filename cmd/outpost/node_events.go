package main

// Node events: a short timeline of what happened to each node (connected,
// dropped, model loaded or failed, update, rollback, restart, pause, sleep,
// wake), shown as "History" in the node details. Kept on the controller in
// node_events.json: at most nodeEventsMax events and nodeEventsAge per node.
// It holds only node events (names of models and error texts from the node),
// never prompts or chat text. The store has its own leaf lock and never takes
// c.mu, so it is safe to call with c.mu held.

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	nodeEventsMax     = 200
	nodeEventsAge     = 30 * 24 * time.Hour
	nodeEventsErrMax  = 300
	nodeEventsTextMax = 160
)

type nodeEvent struct {
	T     time.Time `json:"t"`
	Kind  string    `json:"kind"`            // connected, disconnected, load, load_failed, unload, update, update_failed, rollback, restart, pause, resume, sleep, wake, wake_failed, crash, out_of_memory
	Text  string    `json:"text,omitempty"`  // short, for people
	Error string    `json:"error,omitempty"` // the node's error text, clipped
	// Detail is background to the text: a node's last report before it dropped out, or how it saw the break itself.
	Detail string `json:"detail,omitempty"`
}

type nodeEvents struct {
	mu     sync.Mutex
	path   string
	events map[string][]nodeEvent
	due    bool // a save is booked (saveLocked)
}

// nodeEventsSaveDelay is how long a change to the history waits before it is saved, so that many nodes connecting or
// dropping at once cost one encode of the whole file instead of one each.
var nodeEventsSaveDelay = 2 * time.Second

func (c *Controller) nodeEventsStore() *nodeEvents {
	c.eventsOnce.Do(func() {
		e := &nodeEvents{path: filepath.Join(c.dataDir, "node_events.json"), events: map[string][]nodeEvent{}}
		if b, err := os.ReadFile(e.path); err == nil {
			_ = json.Unmarshal(b, &e.events)
		}
		c.nodeEv = e
	})
	return c.nodeEv
}

// trimNodeEvents drops what is too old (unless the clock may be wrong) and what is over the limit.
func trimNodeEvents(list []nodeEvent, now time.Time, byAge bool) []nodeEvent {
	cut := 0
	for byAge && cut < len(list) && now.Sub(list[cut].T) > nodeEventsAge {
		cut++
	}
	list = list[cut:]
	if len(list) > nodeEventsMax {
		list = list[len(list)-nodeEventsMax:]
	}
	return list
}

// recordNodeEvent adds one event to a node's timeline. Safe with c.mu held.
func (c *Controller) recordNodeEvent(node, kind, text, errText string) {
	c.recordNodeEventAt(node, nodeEvent{T: time.Now(), Kind: kind, Text: text, Error: errText})
}

// recordNodeEventAt is recordNodeEvent for an event with a detail, or one that is only noticed later: it goes
// where its time belongs. Safe with c.mu held.
func (c *Controller) recordNodeEventAt(node string, ev nodeEvent) {
	if node == "" {
		return
	}
	ev.Text, ev.Error, ev.Detail = clipAudit(ev.Text, nodeEventsTextMax), clipAudit(ev.Error, nodeEventsErrMax), clipAudit(ev.Detail, nodeEventsErrMax)
	e := c.nodeEventsStore()
	e.mu.Lock()
	defer e.mu.Unlock()
	list := trimNodeEvents(e.events[node], time.Now(), c.clk.settled(time.Now()))
	i := len(list)
	for i > 0 && list[i-1].T.After(ev.T) {
		i--
	}
	e.events[node] = slices.Insert(list, i, ev)
	e.saveLocked(c)
}

// saveLocked books a save of the history within nodeEventsSaveDelay (at once in tests). A crash loses at most that
// much history. e.mu must be held.
func (e *nodeEvents) saveLocked(c *Controller) {
	if c.dataDir == "" { // a test controller without a data folder must not write into the working directory
		return
	}
	if !asyncStateWrites.get() || controllerClosing.Load() {
		e.writeLocked(c)
		return
	}
	if e.due {
		return
	}
	e.due = true
	time.AfterFunc(nodeEventsSaveDelay, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.due {
			e.writeLocked(c)
		}
	})
}

func (e *nodeEvents) writeLocked(c *Controller) {
	e.due = false
	if b, err := json.Marshal(e.events); err == nil {
		c.files.write(e.path, b, 0o600, keepPlain)
	}
}

// flushNodeEvents writes a booked save of the history now.
func (c *Controller) flushNodeEvents() {
	e := c.nodeEventsStore()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.due {
		e.writeLocked(c)
	}
}

// forgetNodeEvents drops a removed node's timeline.
func (c *Controller) forgetNodeEvents(node string) {
	e := c.nodeEventsStore()
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.events[node]; ok {
		delete(e.events, node)
		e.saveLocked(c)
	}
}

// handleNodeEvents: GET /api/nodes/{id}/events, newest first. Admin only.
func (c *Controller) handleNodeEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	_, ok := c.nodes[id]
	c.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	}
	e := c.nodeEventsStore()
	e.mu.Lock()
	now := time.Now().Round(0) // compared by the wall clock
	list := trimNodeEvents(append([]nodeEvent(nil), e.events[id]...), now, c.clk.settled(now))
	e.mu.Unlock()
	out := make([]nodeEvent, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].T.After(now.Add(clockFuture)) {
			continue // written while the clock was ahead
		}
		out = append(out, list[i])
	}
	writeJSON(w, 200, map[string]any{"events": out})
}
