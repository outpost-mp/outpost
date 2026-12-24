package main

// Call captures: an admin switch (Settings → Chat, off by default) that keeps the exact request and reply of
// the last few model calls, so prompt tuning and "why did it answer that" can see the text the model saw.
//
// Rules (survey 2026-12b idea 12, approved by Mark 2026-12-21):
//   - Controller memory only. Nothing is written to disk, to a backup or to a node; a restart clears them.
//   - Short life: a capture is dropped after captureLife, and the ring holds at most the number the admin chose.
//   - Turning the switch off drops every capture at once.
//   - Admins only can read them (the routes are not in userAny, so scopeGate keeps everyone else out).
//   - Visible: only chat answers' calls are kept (the context carries a captureIDs collector), and every such
//     answer shows "Exact prompt kept" to whoever reads the chat. The side calls of such an answer (a summary of
//     older messages, a memory question) are not kept (withoutCapture). Tasks, the /v1 API, 3D models and titles
//     are never kept: they carry no marker.
//   - Reading one is written to the audit log.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	captureLife     = 24 * time.Hour
	captureMaxBytes = 512 << 10 // per capture: request and reply together; longer text is cut
)

// captureChoices are the ring sizes the Settings menu offers; 0 is off.
var captureChoices = map[int]bool{0: true, 10: true, 25: true, 50: true}

type callCapture struct {
	ID      string           `json:"id"`
	At      time.Time        `json:"at"`
	Node    string           `json:"node"`
	Label   string           `json:"label"` // what the call was for: Chat, Project chat, a task step
	Model   string           `json:"model,omitempty"`
	Request json.RawMessage  `json:"request"` // the InferenceSpec as sent to the node: messages, tools, parameters
	Reply   *InferenceOutput `json:"reply,omitempty"`
	Error   string           `json:"error,omitempty"`
	Cut     bool             `json:"cut,omitempty"` // the request or reply was longer than captureMaxBytes and was shortened
	chat    string           // the chat it answered: its captures go when the chat is deleted
}

type captureStore struct {
	mu   sync.Mutex
	list []*callCapture // oldest first
}

// captureKeep is the ring size the admin chose (0 = off).
func (c *Controller) captureKeep() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.KeepCalls
}

// captureIDs collects the ids of the calls kept while one answer is made, so the answer can point at them.
type captureIDs struct {
	mu   sync.Mutex
	ids  []string
	chat string // id of the chat being answered
}

type captureCtxKey struct{}

// withCaptureIDs returns a context whose model calls add their capture ids to the returned collector.
func withCaptureIDs(ctx context.Context, chatID string) (context.Context, *captureIDs) {
	ids := &captureIDs{chat: chatID}
	return context.WithValue(ctx, captureCtxKey{}, ids), ids
}

func (x *captureIDs) list() []string {
	if x == nil {
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]string(nil), x.ids...)
}

// withoutCapture is for a chat answer's side calls (its summary, the memory question), which are never kept.
func withoutCapture(ctx context.Context) context.Context {
	return context.WithValue(ctx, captureCtxKey{}, (*captureIDs)(nil))
}

// recordCapture keeps one finished (or failed) call when captures are on.
func (c *Controller) recordCapture(ctx context.Context, node, label string, spec InferenceSpec, out *InferenceOutput, callErr error) {
	ids, ok := ctx.Value(captureCtxKey{}).(*captureIDs)
	if !ok || ids == nil {
		return // not a chat answer: nothing would tell its reader, so it is never kept
	}
	if c.captureKeep() <= 0 {
		return
	}
	spec.KV = nil // the chat cache's name and key stay with the chat, never in a capture
	// Pictures are kept as a short note, not their data: the text is what a capture is for.
	msgs := make([]ChatMessage, len(spec.Messages)) // a copy: the caller still holds the original
	for i, m := range spec.Messages {
		if len(m.Images) > 0 {
			notes := make([]string, len(m.Images))
			for j, im := range m.Images {
				notes[j] = fmt.Sprintf("[picture, %d KB, not kept]", len(im)/1024)
			}
			m.Images = notes
		}
		msgs[i] = m
	}
	spec.Messages = msgs
	specJSON, _ := json.Marshal(spec)
	cp := &callCapture{ID: newID("cap"), At: time.Now(), Node: c.nodeLabel(node), Label: label, chat: ids.chat}
	cp.Request = json.RawMessage(specJSON)
	if len(specJSON) > captureMaxBytes*3/4 {
		// Too long to keep whole: keep it as a quoted, shortened string so it is still valid JSON, and leave
		// a quarter of the room for the reply.
		// Quoting writes every quote and backslash twice, so the text is cut again until the quoted form fits.
		const most = captureMaxBytes * 3 / 4
		cut := specJSON[:cutRune(specJSON, most)]
		short, _ := json.Marshal(string(cut))
		for len(short) > most {
			cut = cut[:cutRune(cut, len(cut)*9/10)]
			short, _ = json.Marshal(string(cut))
		}
		cp.Request, cp.Cut = short, true
	}
	if out != nil {
		r := *out
		room := max(0, captureMaxBytes-len(cp.Request))
		if len(r.Text)+len(r.Reasoning) > room {
			r.Reasoning = clipCapture(r.Reasoning, room/4)
			r.Text = clipCapture(r.Text, room-len(r.Reasoning))
			cp.Cut = true
		}
		cp.Reply, cp.Model = &r, r.Model
	}
	if callErr != nil {
		cp.Error = callErr.Error()
	}
	s := &c.captures
	s.mu.Lock()
	keep := c.captureKeep() // read again under the store's lock: the switch may have gone off during the call (lock order: captures.mu, then c.mu)
	// A chat deleted while this call ran keeps nothing: removeChat takes the chat off the list first and drops its
	// captures after, so under this lock either the chat is seen gone here or the capture is there to be dropped.
	if keep <= 0 || (ids.chat != "" && c.getChat(ids.chat) == nil) {
		s.mu.Unlock()
		return
	}
	s.list = append(s.list, cp)
	s.pruneLocked(keep, time.Now())
	s.mu.Unlock()
	ids.mu.Lock()
	ids.ids = append(ids.ids, cp.ID)
	ids.mu.Unlock()
}

func clipCapture(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return clipBytes(s, n) + "\n[… cut: longer than the capture keeps]"
}

// pruneLocked drops captures past their life and the oldest past the ring size.
func (s *captureStore) pruneLocked(keep int, now time.Time) {
	cut := now.Add(-captureLife)
	i := 0
	for i < len(s.list) && (s.list[i].At.Before(cut) || len(s.list)-i > keep) {
		s.list[i] = nil
		i++
	}
	s.list = append(s.list[:0], s.list[i:]...)
}

// clearCaptures drops everything (the switch was turned off).
func (c *Controller) clearCaptures() {
	c.captures.mu.Lock()
	c.captures.list = nil
	c.captures.mu.Unlock()
}

// dropCaptures drops the kept calls of a chat that was deleted.
func (c *Controller) dropCaptures(chatID string) {
	c.captures.mu.Lock()
	c.captures.list = slices.DeleteFunc(c.captures.list, func(x *callCapture) bool { return x.chat == chatID })
	c.captures.mu.Unlock()
}

// captureLoop drops expired captures even when no new call arrives.
func (c *Controller) captureLoop() {
	for range time.Tick(10 * time.Minute) {
		keep := c.captureKeep()
		c.captures.mu.Lock()
		c.captures.pruneLocked(keep, time.Now())
		c.captures.mu.Unlock()
	}
}

// handleCaptures lists the kept calls, newest first, without their text (admins only).
func (c *Controller) handleCaptures(w http.ResponseWriter, r *http.Request) {
	keep := c.captureKeep()
	c.captures.mu.Lock()
	c.captures.pruneLocked(keep, time.Now())
	out := make([]map[string]any, 0, len(c.captures.list))
	for i := len(c.captures.list) - 1; i >= 0; i-- {
		cp := c.captures.list[i]
		out = append(out, map[string]any{"id": cp.ID, "at": cp.At, "node": cp.Node, "label": cp.Label, "model": cp.Model, "error": cp.Error, "cut": cp.Cut, "expires": cp.At.Add(captureLife)})
	}
	c.captures.mu.Unlock()
	writeJSON(w, 200, map[string]any{"keep": keep, "life_hours": int(captureLife / time.Hour), "calls": out})
}

// handleCapture returns one kept call in full (admins only).
func (c *Controller) handleCapture(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	keep := c.captureKeep()
	c.captures.mu.Lock()
	c.captures.pruneLocked(keep, time.Now())
	var found *callCapture
	for _, cp := range c.captures.list {
		if cp.ID == id {
			found = cp
			break
		}
	}
	c.captures.mu.Unlock()
	if found != nil {
		c.audit(r, "calls.view", found.ID+" ("+found.Label+" on "+found.Node+")")
	}
	if found == nil {
		writeJSON(w, 404, map[string]string{"error": "this call is no longer kept (captures last 24 hours, and turning them off drops them)"})
		return
	}
	writeJSON(w, 200, found)
}
