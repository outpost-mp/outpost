package main

// Pushed cluster state (idea 36). Instead of each browser tab asking for
// /api/state, the task list and the projects every 2 seconds, a tab opens
// one server-sent event stream. One goroutine builds the payload once a
// second while anyone is listening and sends it only when it changed, so
// several tabs cost one build, and an idle cluster sends almost nothing.
// The browser falls back to polling when the stream fails (for example
// behind a proxy that buffers it).
//
// A tab in the background asks with quiet=1: nobody is looking, so it gets the
// changes every stateQuietEvery instead of every second (a new browser
// notification still at once), and when it comes to the front it opens a new
// stream, which starts with everything as it is now.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"
)

var (
	statePushEvery  = time.Second
	stateQuietEvery = 10 * time.Second
)

// A payload holds the cluster state and the lists the sidebar and pages
// show: tasks, projects, task groups and chats. Of these each tab is sent only
// what differs from what that tab last received: a list, a node's record, or
// another part of the state. In a big cluster some node reports every moment,
// and sending all of them again each second was most of what an open page cost.
// The browser keeps its copy of what is left out. A page from before patches
// (it does not ask with patch=1) gets the whole state each time.

type stateHub struct {
	mu   sync.Mutex
	subs map[chan []byte]*stateSub
	last map[string]*stateParts // by user id: each person is sent only their own tasks, chats and projects
	on   bool
}

// stateSub is one open tab: who it is, how it wants the state, and what it last received.
type stateSub struct {
	user         *User
	patch, quiet bool
	sent         *stateParts
	lookedAt     time.Time // when it was last given what is new, or there was nothing new
}

// stateLists are the parts sent only when they changed, in payload order.
var stateLists = []string{"tasks", "projects", "groups", "chats"}

// stateParts are the encoded parts of one payload. They are not changed once built.
type stateParts struct {
	state      map[string][]byte // by key of the state, without the nodes
	nodes      []statePiece      // in the order of the page
	lists      map[string][]byte // by name in stateLists
	notifyLast int               // newest browser notification; the tab fetches them only when it moves
	tasks      []taskSummary     // what lists["tasks"] was made from
}

type statePiece struct {
	id string
	b  []byte
}

// sameTask compares by value, so that a list of thousands is encoded only when one changed. An end time is never
// changed in place: a task that ends again gets a new one.
func sameTask(a, b taskSummary) bool {
	if a.Ended != b.Ended && (a.Ended == nil || b.Ended == nil || !a.Ended.Equal(*b.Ended)) {
		return false
	}
	a.Ended = b.Ended
	return a == b
}

func (c *Controller) stateParts(u *User) *stateParts { return c.statePartsAfter(u, nil) }

// statePartsAfter builds the parts as they are now. before is an earlier result for the same person, or nil.
func (c *Controller) statePartsAfter(u *User, before *stateParts) *stateParts {
	p := &stateParts{lists: map[string][]byte{}}
	p.state, p.nodes = c.statePieces(u)
	p.tasks = c.taskSummaries(u.ID)
	if before != nil && slices.EqualFunc(p.tasks, before.tasks, sameTask) {
		p.tasks, p.lists["tasks"] = before.tasks, before.lists["tasks"]
	} else {
		p.lists["tasks"], _ = json.Marshal(p.tasks)
	}
	p.lists["projects"], _ = json.Marshal(c.projectList(u.ID))
	p.lists["groups"], _ = json.Marshal(c.groupList(u.ID))
	p.lists["chats"], _ = json.Marshal(c.chatSummaries(u.ID))
	p.notifyLast = c.notifySeq(u.ID)
	return p
}

// notifySeq is the newest browser notification for this person.
func (c *Controller) notifySeq(user string) int {
	c.nt.mu.Lock()
	defer c.nt.mu.Unlock()
	return c.nt.lastForLocked(user)
}

// statePieces is stateJSON in pieces: the nodes one by one, and everything else by its key.
func (c *Controller) statePieces(u *User) (map[string][]byte, []statePiece) {
	enc := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			log.Printf("encoding the cluster state failed: %v", explainErr(err))
			return []byte("null")
		}
		return b
	}
	state, nodes := map[string][]byte{}, []statePiece{}
	c.withState(u, func(st map[string]any) {
		for k, v := range st {
			if list, ok := v.([]nodeView); ok && k == "nodes" {
				for _, n := range list {
					nodes = append(nodes, statePiece{n.ID, enc(n)})
				}
				continue
			}
			state[k] = enc(v)
		}
	})
	return state, nodes
}

func (p *stateParts) equal(o *stateParts) bool {
	if p == o {
		return true
	}
	return o != nil && p.notifyLast == o.notifyLast && maps.EqualFunc(p.state, o.state, bytes.Equal) && maps.EqualFunc(p.lists, o.lists, bytes.Equal) &&
		slices.EqualFunc(p.nodes, o.nodes, func(a, b statePiece) bool { return a.id == b.id && bytes.Equal(a.b, b.b) })
}

// payload encodes p for a tab that already has sent (nil: a new tab). With patch the state holds only what changed.
func (p *stateParts) payload(sent *stateParts, patch bool) []byte {
	var b bytes.Buffer
	keys := slices.Sorted(maps.Keys(p.state))
	if patch && sent != nil && slices.Equal(keys, slices.Sorted(maps.Keys(sent.state))) { // a key more or less: the person's role changed
		b.WriteString(`{"patch":{`)
		p.writePatch(&b, keys, sent)
	} else {
		b.WriteString(`{"state":{`)
		for _, k := range keys {
			writeMember(&b, k, p.state[k])
		}
		writeMember(&b, "nodes", nodesJSON(p.nodes))
	}
	b.WriteByte('}')
	for _, k := range stateLists {
		if sent == nil || !bytes.Equal(sent.lists[k], p.lists[k]) {
			writeMember(&b, k, p.lists[k])
		}
	}
	fmt.Fprintf(&b, `,"notify_last":%d}`, p.notifyLast)
	return b.Bytes()
}

// writePatch writes the state's parts that differ from sent: "nodes" has the records that are new or changed, and
// "node_ids" says which nodes there are and in which order, when that changed.
func (p *stateParts) writePatch(b *bytes.Buffer, keys []string, sent *stateParts) {
	for _, k := range keys {
		if !bytes.Equal(p.state[k], sent.state[k]) {
			writeMember(b, k, p.state[k])
		}
	}
	had := make(map[string][]byte, len(sent.nodes))
	for _, n := range sent.nodes {
		had[n.id] = n.b
	}
	var changed []statePiece
	for _, n := range p.nodes {
		if !bytes.Equal(had[n.id], n.b) {
			changed = append(changed, n)
		}
	}
	if len(changed) > 0 {
		writeMember(b, "nodes", nodesJSON(changed))
	}
	if !slices.EqualFunc(p.nodes, sent.nodes, func(x, y statePiece) bool { return x.id == y.id }) {
		ids := make([]string, len(p.nodes))
		for i, n := range p.nodes {
			ids[i] = n.id
		}
		j, _ := json.Marshal(ids)
		writeMember(b, "node_ids", j)
	}
}

// writeMember adds one member to the JSON object being written in b.
func writeMember(b *bytes.Buffer, key string, v []byte) {
	if last := b.Bytes()[b.Len()-1]; last != '{' {
		b.WriteByte(',')
	}
	fmt.Fprintf(b, "%q:", key)
	b.Write(v)
}

func nodesJSON(nodes []statePiece) []byte {
	b := []byte{'['}
	for i, n := range nodes {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, n.b...)
	}
	return append(b, ']')
}

// subscribe returns a channel of payloads, starting with a full one.
func (h *stateHub) subscribe(c *Controller, u *User) (chan []byte, func()) {
	return h.subscribeAs(c, &stateSub{user: u})
}

func (h *stateHub) subscribeAs(c *Controller, s *stateSub) (chan []byte, func()) {
	ch, u := make(chan []byte, 2), s.user
	// h.last is kept up to date only while the person has a tab open. Without one it can be hours old, or
	// from before their role changed, so it is built again.
	h.mu.Lock()
	last := h.currentLocked(u.ID)
	h.mu.Unlock()
	if last == nil {
		last = c.stateParts(u)
	}
	h.mu.Lock()
	start := !h.on // decided in the same step that adds the tab: run stops when it sees no tabs
	h.on = true
	if h.subs == nil {
		h.subs = map[chan []byte]*stateSub{}
	}
	if h.last == nil {
		h.last = map[string]*stateParts{}
	}
	if cur := h.currentLocked(u.ID); cur != nil {
		last = cur // another tab of theirs opened meanwhile
	}
	h.last[u.ID] = last
	// The tab starts from what it is sent here; later payloads are diffed against it.
	s.sent, s.lookedAt = last, time.Now()
	h.subs[ch] = s
	ch <- last.payload(nil, s.patch)
	h.mu.Unlock()
	if start {
		go h.run(c, statePushEvery)
	}
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

// currentLocked is the last payload built for a person who has a tab in front now, else nil: with only tabs in the
// background it is seconds old. h.mu held.
func (h *stateHub) currentLocked(user string) *stateParts {
	for _, s := range h.subs {
		if s.user.ID == user && !s.quiet {
			return h.last[user]
		}
	}
	return nil
}

// due reports whether this tab may be sent something now.
func (s *stateSub) due(now time.Time, notifySeq int) bool {
	return !s.quiet || s.sent.notifyLast != notifySeq || now.Sub(s.lookedAt) >= stateQuietEvery
}

// closeAll ends every tab's stream. A stream never ends by itself, so on shutdown each open tab would
// otherwise hold the controller for the whole shutdownGrace; the browser connects again on its own.
func (h *stateHub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		close(ch)
		delete(h.subs, ch)
	}
}

func (h *stateHub) run(c *Controller, every time.Duration) {
	for {
		time.Sleep(every)
		now, seq := time.Now(), map[string]int{} // seq: each person's newest notification
		h.mu.Lock()
		if len(h.subs) == 0 {
			h.on, h.last = false, nil
			h.mu.Unlock()
			return
		}
		users, before := map[string]*User{}, map[string]*stateParts{} // users: everyone with a tab; before: those for whom it is time
		for _, s := range h.subs {
			id := s.user.ID
			if users[id] == nil {
				seq[id] = c.notifySeq(id)
			}
			if users[id] = s.user; s.due(now, seq[id]) {
				before[id] = h.last[id]
			}
		}
		h.mu.Unlock()
		gone, parts := map[string]bool{}, map[string]*stateParts{}
		for id := range users {
			fresh := c.currentUser(id)
			if fresh == nil {
				gone[id] = true // disabled while the tab was open: end its stream
				continue
			}
			if last, ok := before[id]; ok {
				p := c.statePartsAfter(fresh, last)
				if p.equal(last) {
					p = last
				}
				parts[id] = p
			}
		}
		h.mu.Lock()
		for id, p := range parts {
			h.last[id] = p
		}
		for ch, s := range h.subs {
			if gone[s.user.ID] {
				close(ch)
				delete(h.subs, ch)
				continue
			}
			p := parts[s.user.ID]
			if p == nil || !s.due(now, seq[s.user.ID]) {
				continue
			}
			if p.equal(s.sent) {
				s.lookedAt = now
				continue
			}
			select {
			case ch <- p.payload(s.sent, s.patch):
				s.sent, s.lookedAt = p, now
			default: // a slow tab gets the next one, with whatever it missed
			}
		}
		h.mu.Unlock()
	}
}

func (c *Controller) handleStateEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, 500, map[string]string{"error": "this connection cannot stream the answer: ask without streaming, or check the proxy in front of Outpost"})
		return
	}
	q := r.URL.Query()
	ch, cancel := c.stateHub.subscribeAs(c, &stateSub{user: c.me(r), patch: q.Get("patch") == "1", quiet: q.Get("quiet") == "1"})
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	// Compressed when the browser takes it: a payload is mostly the same node records each second, so gzip makes it
	// 10 to 25 times smaller (about 420 KB a second becomes about 25 KB with 200 nodes). Each event is flushed whole.
	out, flush := io.Writer(w), fl.Flush
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer zw.Close()
		out, flush = zw, func() { _ = zw.Flush(); fl.Flush() }
	}
	fmt.Fprint(out, "retry: 3000\n\n")
	flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case b, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(out, "event: state\ndata: %s\n\n", b)
			flush()
		case <-ping.C:
			if !c.streamStillOK(r, "", "") { // signed out, token deleted or account switched off since it opened
				return
			}
			fmt.Fprint(out, livePing) // not a comment: the page must see that the stream is alive
			flush()
		}
	}
}
