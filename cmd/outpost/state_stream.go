package main

// Pushed cluster state (idea 36). Instead of each browser tab asking for
// /api/state, the task list and the projects every 2 seconds, a tab opens
// one server-sent event stream. One goroutine builds the payload once a
// second while anyone is listening and sends it only when it changed, so
// several tabs cost one build, and an idle cluster sends almost nothing.
// The browser falls back to polling when the stream fails (for example
// behind a proxy that buffers it).

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

var statePushEvery = time.Second

// A payload holds the cluster state and the lists the sidebar and pages
// show: tasks, projects, task groups and chats. Node heartbeats change the
// state every few seconds, but the lists (the task list is the biggest part)
// change far less often, so each tab is sent a list only when it differs
// from what that tab last received. The browser keeps its copy of a list
// that is left out.

type stateHub struct {
	mu   sync.Mutex
	subs map[chan []byte]*stateSub
	last map[string]*stateParts // by user id: each person is sent only their own tasks, chats and projects
	on   bool
}

// stateSub is one open tab: what it last received and who it is.
type stateSub struct {
	sent stateSent
	user *User
}

// stateLists are the parts sent only when they changed, in payload order.
var stateLists = []string{"tasks", "projects", "groups", "chats"}

// stateParts are the encoded parts of one payload.
type stateParts struct {
	state      []byte
	lists      map[string][]byte // by name in stateLists
	notifyLast int               // newest browser notification; the tab fetches them only when it moves
}

// stateSent is what one tab last received of each list.
type stateSent map[string][]byte

func (c *Controller) stateParts(u *User) *stateParts {
	p := &stateParts{lists: map[string][]byte{}}
	p.state = c.stateJSON(u)
	p.lists["tasks"], _ = json.Marshal(c.taskSummaries(u.ID))
	p.lists["projects"], _ = json.Marshal(c.projectList(u.ID))
	p.lists["groups"], _ = json.Marshal(c.groupList(u.ID))
	p.lists["chats"], _ = json.Marshal(c.chatSummaries(u.ID))
	c.nt.mu.Lock()
	p.notifyLast = c.nt.lastForLocked(u.ID)
	c.nt.mu.Unlock()
	return p
}

func (p *stateParts) equal(o *stateParts) bool {
	if o == nil || p.notifyLast != o.notifyLast || !bytes.Equal(p.state, o.state) {
		return false
	}
	for _, k := range stateLists {
		if !bytes.Equal(p.lists[k], o.lists[k]) {
			return false
		}
	}
	return true
}

// payload encodes p for a tab that already has sent (nil: a new tab).
func (p *stateParts) payload(sent stateSent) []byte {
	var b bytes.Buffer
	n := len(p.state) + 64
	for _, v := range p.lists {
		n += len(v) + 16
	}
	b.Grow(n)
	b.WriteString(`{"state":`)
	b.Write(p.state)
	for _, k := range stateLists {
		if v, ok := sent[k]; !ok || !bytes.Equal(v, p.lists[k]) {
			fmt.Fprintf(&b, `,%q:`, k)
			b.Write(p.lists[k])
		}
	}
	fmt.Fprintf(&b, `,"notify_last":%d}`, p.notifyLast)
	return b.Bytes()
}

// sentAll records that a tab now has every list in p.
func (p *stateParts) sentAll(sent stateSent) {
	for _, k := range stateLists {
		sent[k] = p.lists[k]
	}
}

// subscribe returns a channel of payloads, starting with a full one.
func (h *stateHub) subscribe(c *Controller, u *User) (chan []byte, func()) {
	ch := make(chan []byte, 2)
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
		last = cur // another tab of theirs opened meanwhile: both are diffed against the same payload
	}
	h.last[u.ID] = last
	// The tab starts from what it is sent here; later payloads are diffed against it.
	sent := stateSent{}
	last.sentAll(sent)
	h.subs[ch] = &stateSub{sent: sent, user: u}
	ch <- last.payload(nil)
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

// currentLocked is the last payload built for a person who has a tab open now, else nil. h.mu held.
func (h *stateHub) currentLocked(user string) *stateParts {
	for _, s := range h.subs {
		if s.user.ID == user {
			return h.last[user]
		}
	}
	return nil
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
		h.mu.Lock()
		if len(h.subs) == 0 {
			h.on, h.last = false, nil
			h.mu.Unlock()
			return
		}
		users := map[string]*User{}
		for _, s := range h.subs {
			users[s.user.ID] = s.user
		}
		h.mu.Unlock()
		parts := map[string]*stateParts{}
		for id, u := range users {
			if fresh := c.currentUser(id); fresh != nil {
				u = fresh
			}
			parts[id] = c.stateParts(u)
		}
		h.mu.Lock()
		for id, p := range parts {
			if p.equal(h.last[id]) {
				continue
			}
			h.last[id] = p
			for ch, s := range h.subs {
				if s.user.ID != id {
					continue
				}
				if c.currentUser(id) == nil { // disabled while the tab was open: end its stream
					close(ch)
					delete(h.subs, ch)
					continue
				}
				select {
				case ch <- p.payload(s.sent):
					p.sentAll(s.sent)
				default: // a slow tab gets the next one, with whatever it missed
				}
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
	ch, cancel := c.stateHub.subscribe(c, c.me(r))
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
