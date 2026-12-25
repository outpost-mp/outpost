package main

// Try a model on my chats: the person picks a node that has the candidate model loaded, and the
// controller replays the last plain question of each of their own recent chats on it, one after the
// other, so they can read the new answers beside the old ones with the speeds. The replay sends
// only the one prompt (not the chat's history, instructions or attachments), so it is a quick
// look, not an exact repeat. Like Compare it lives in memory for an hour and a restart forgets it.
// The copy of the chat text belongs to the person who started it: nobody else can read or stop it,
// and only chats they own are used. No judge model: the person reads and decides.

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	tryoutKeep       = time.Hour
	maxTryoutsEach   = 3
	tryoutMaxPrompts = 10
	tryoutPromptMax  = 4000
)

type TryoutSide struct {
	Model  string  `json:"model,omitempty"`
	Status string  `json:"status,omitempty"` // candidate only: waiting | working | done | failed | stopped
	Text   string  `json:"text,omitempty"`
	Error  string  `json:"error,omitempty"`
	Tokens int     `json:"tokens,omitempty"`
	TPS    float64 `json:"tok_s,omitempty"`
}

type TryoutItem struct {
	Title     string     `json:"title"`
	Prompt    string     `json:"prompt"`
	Original  TryoutSide `json:"original"`
	Candidate TryoutSide `json:"candidate"`
}

type Tryout struct {
	ID      string       `json:"id"`
	Owner   string       `json:"-"`
	Node    string       `json:"node"`  // display name
	Model   string       `json:"model"` // the candidate
	Items   []TryoutItem `json:"items"`
	Created time.Time    `json:"created"`
	Done    bool         `json:"done"`

	cancel  context.CancelFunc
	stopped bool
}

type tryoutStore struct {
	mu sync.Mutex
	m  map[string]*Tryout
}

func (c *Controller) tryouts() *tryoutStore {
	c.tryOnce.Do(func() { c.tryo = &tryoutStore{m: map[string]*Tryout{}} })
	return c.tryo
}

func (c *Controller) tryoutRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/tryouts", c.auth(c.handleTryoutStart))
	mux.HandleFunc("GET /api/tryouts/{id}", c.auth(c.handleTryoutGet))
	mux.HandleFunc("DELETE /api/tryouts/{id}", c.auth(c.handleTryoutStop))
}

// tryoutPrompts picks up to n last question and answer pairs from the person's own recent plain chats.
// Chats of projects, with connectors, code runs, attachments or text from outside the cluster are left out:
// the new model could not answer them the same way, and outside text must not be replayed.
func (c *Controller) tryoutPrompts(uid string, n int) []TryoutItem {
	type pick struct {
		at   time.Time
		item TryoutItem
	}
	var picks []pick
	c.chatMu.Lock()
	for _, ch := range c.chats {
		ch.mu.Lock()
		if owns(uid, ch.Owner) && !ch.Archived && ch.ProjectID == "" && len(ch.Connectors) == 0 && !chatRanCode(ch) && len(ch.Stashes) == 0 {
			if it, ok := lastTurnPair(ch); ok {
				picks = append(picks, pick{ch.Updated, it})
			}
		}
		ch.mu.Unlock()
	}
	c.chatMu.Unlock()
	sort.Slice(picks, func(i, j int) bool { return picks[i].at.After(picks[j].at) })
	var out []TryoutItem
	for _, p := range picks {
		if len(out) >= n {
			break
		}
		out = append(out, p.item)
	}
	return out
}

// lastTurnPair is the last question of the chat with the answer that followed it. ch.mu must be held.
func lastTurnPair(ch *Chat) (TryoutItem, bool) {
	for i := len(ch.Messages) - 2; i >= 0; i-- {
		q, a := ch.Messages[i], ch.Messages[i+1]
		if q.Role != "user" || a.Role != "assistant" {
			continue
		}
		text := strings.TrimSpace(q.Text)
		if text == "" || len([]rune(text)) > tryoutPromptMax || q.Auto != "" || q.From != "" || q.Outside || q.ReplyTo != "" ||
			len(q.Images) > 0 || len(q.Docs) > 0 || len(q.Tasks) > 0 || strings.HasPrefix(text, "/") {
			return TryoutItem{}, false
		}
		if a.Error != "" || a.Outside || strings.TrimSpace(a.Text) == "" || a.Cmd != "" || len(a.Runs) > 0 || len(a.Sources) > 0 || a.Research != nil || len(a.Reads) > 0 {
			return TryoutItem{}, false
		}
		return TryoutItem{Title: firstLine(ch.Title, 80), Prompt: text, Original: TryoutSide{Model: a.Model, Text: a.Text, TPS: a.TPS}, Candidate: TryoutSide{Status: "waiting"}}, true
	}
	return TryoutItem{}, false
}

func (c *Controller) handleTryoutStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node  string `json:"node"`
		Count int    `json:"count"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.Count <= 0 {
		req.Count = 5
	}
	req.Count = min(req.Count, tryoutMaxPrompts)
	if req.Node == "" || !c.compareReady(req.Node) {
		writeJSON(w, 400, map[string]string{"error": "pick a node that is online and has the model loaded"})
		return
	}
	uid := c.me(r).ID
	items := c.tryoutPrompts(uid, req.Count)
	if len(items) == 0 {
		writeJSON(w, 400, map[string]string{"error": "none of your recent chats can be replayed: plain chats with a question and an answer, without attachments, connectors or project files, are used"})
		return
	}
	t := &Tryout{ID: newID("try"), Owner: uid, Node: c.nodeLabel(req.Node), Model: c.loadedModelOf(req.Node), Items: items, Created: time.Now()}
	s := c.tryouts()
	s.mu.Lock()
	mine := 0
	for id, o := range s.m {
		if time.Since(o.Created) > tryoutKeep && o.Done {
			delete(s.m, id)
		} else if owns(uid, o.Owner) && !o.Done {
			mine++
		}
	}
	if mine >= maxTryoutsEach {
		s.mu.Unlock()
		writeJSON(w, 400, map[string]string{"error": "you already have try-outs running; wait for one to finish or stop it"})
		return
	}
	ctx, cancel := context.WithTimeout(asUser(context.Background(), uid), time.Duration(len(items))*(lineLongest(chatWait)+chatTimeout))
	t.cancel = cancel
	s.m[t.ID] = t
	s.mu.Unlock()
	go func() {
		defer cancel()
		for i := range t.Items {
			c.tryoutOne(ctx, t, i, req.Node)
		}
		s.mu.Lock()
		t.Done = true
		if t.stopped {
			delete(s.m, t.ID) // stopped by its owner: gone once the node is free again
		}
		s.mu.Unlock()
	}()
	writeJSON(w, 200, map[string]string{"id": t.ID})
}

func (c *Controller) tryoutUpdate(t *Tryout, i int, f func(s *TryoutSide)) {
	st := c.tryouts()
	st.mu.Lock()
	f(&t.Items[i].Candidate)
	st.mu.Unlock()
}

func (c *Controller) tryoutOne(ctx context.Context, t *Tryout, i int, node string) {
	st := c.tryouts()
	st.mu.Lock()
	prompt := t.Items[i].Prompt
	st.mu.Unlock()
	if err := ctx.Err(); err != nil { // stopped at an earlier question: a node that is free right now would still be given one
		c.tryoutUpdate(t, i, func(s *TryoutSide) {
			if s.Status, s.Error = compareStatus(ctx, err), explainErr(err); s.Status == "stopped" {
				s.Error = "stopped"
			}
		})
		return
	}
	got, err := c.acquireNodeWhere(ctx, node, nil, nil, chatWait)
	if err != nil {
		c.tryoutUpdate(t, i, func(s *TryoutSide) { s.Status, s.Error = compareStatus(ctx, err), explainErr(err) })
		return
	}
	defer c.releaseNode(got)
	model := c.loadedModelOf(got)
	c.tryoutUpdate(t, i, func(s *TryoutSide) { s.Status, s.Model = "working", model })
	maxOut := chatOutCap(c.nodeCtx(got), c.nodeSpeed(got))
	out, err := c.runInferenceJob(ctx, got, InferenceSpec{Messages: []ChatMessage{
		{Role: "system", Content: chatBase()},
		{Role: "user", Content: prompt},
	}, Params: InferenceParams{MaxTokens: maxOut}}, "Try-out", chatTimeout)
	c.tryoutUpdate(t, i, func(s *TryoutSide) {
		if err != nil {
			s.Status, s.Error = compareStatus(ctx, err), explainErr(err)
			if s.Status == "stopped" {
				s.Error = "stopped"
			}
			return
		}
		s.Status, s.Text, s.Tokens, s.TPS = "done", out.Text, out.OutputTokens, out.TokensPerSec
		if out.FinishReason == "length" {
			s.Text += "\n\n…(cut off at the length limit)"
		}
	})
}

// tryoutOwned finds a try-out of the caller's; someone else's looks the same as one that is gone.
func (c *Controller) tryoutOwned(r *http.Request) *Tryout {
	st := c.tryouts()
	st.mu.Lock()
	defer st.mu.Unlock()
	t := st.m[r.PathValue("id")]
	if t == nil || !owns(c.me(r).ID, t.Owner) || (t.Done && time.Since(t.Created) > tryoutKeep) {
		return nil
	}
	return t
}

func (c *Controller) handleTryoutGet(w http.ResponseWriter, r *http.Request) {
	t := c.tryoutOwned(r)
	var snap *Tryout
	if t != nil {
		st := c.tryouts()
		st.mu.Lock()
		cp := *t
		cp.Items = append([]TryoutItem(nil), t.Items...)
		snap = &cp
		st.mu.Unlock()
	}
	if snap == nil {
		writeJSON(w, 404, map[string]string{"error": "that try-out is gone (they are kept for an hour)"})
		return
	}
	writeJSON(w, 200, snap)
}

func (c *Controller) handleTryoutStop(w http.ResponseWriter, r *http.Request) {
	t := c.tryoutOwned(r)
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": "no such try-out"})
		return
	}
	st := c.tryouts()
	st.mu.Lock()
	t.stopped = true
	if t.Done {
		delete(st.m, t.ID)
	}
	st.mu.Unlock()
	t.cancel()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// chatRanCode: a program ran in this chat (its prompts may hold private data). Run code merely being on
// does not count, since new chats start with it on.
func chatRanCode(ch *Chat) bool {
	for _, m := range ch.Messages {
		if len(m.Runs) > 0 {
			return true
		}
	}
	return false
}
