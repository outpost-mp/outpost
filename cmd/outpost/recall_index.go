package main

// Meaning search for past chats (search_chats in recall.go). Words alone miss a chat that said the same thing in
// other words, so the controller keeps one embedding vector per piece of each chat of a person who turned recall
// on, and search_chats ranks chats by meaning and by words together (reciprocal rank fusion, as in the stash).
//
// The vectors are made by the library's embedding model on a node (embed.go): each batch is an ordinary embed job,
// and the node keeps nothing of it. The vectors and a hash of each piece are kept on the controller beside the chat
// (chats/<id>.recall, no chat text in it) and are deleted with the chat, and for everyone whose recall is off. With no
// embedding model, no node to run it, or a chat not indexed yet, search_chats falls back to words, as before.
//
// Indexing runs in the background (recallIndexLoop): only chats that have settled (no answer on its way, quiet for
// a couple of minutes), only pieces that changed (a piece's vector is reused while its text hash is the same), and a
// bounded number of pieces per pass, so it never holds a node for long.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	recallIdxChunkChars = 1200             // characters per piece
	recallIdxMsgChars   = 6000             // characters of one message that are indexed
	recallIdxMaxChunks  = 64               // pieces of one chat (the start and the end of a longer one)
	recallIdxMaxTotal   = 100000           // pieces in all (about 300 MB of vectors at 768 numbers each)
	recallIdxPassChunks = 512              // new pieces embedded in one pass
	recallIdxSettle     = 2 * time.Minute  // a chat is indexed once it has been quiet this long
	recallIdxEvery      = 15 * time.Minute // between passes when nothing is left to do
	recallIdxPassTime   = 30 * time.Minute // one pass at most
	recallQueryWait     = 30 * time.Second // embedding the question at most; then words only
	recallMinCos        = 0.5              // a chat this close in meaning to the question is a match
	recallFileExt       = ".recall"
)

// recallEmbedFn embeds texts with the library's default embedding model; tests replace it.
var recallEmbedFn = func(c *Controller, ctx context.Context, role string, texts []string) (*EmbedResult, error) {
	return c.Embed(ctx, "", role, texts)
}

// recallVecs is one chat's pieces: their hashes, the message each starts at (-1: the title) and their vectors.
type recallVecs struct {
	Model string   `json:"model"`
	Dim   int      `json:"dim"`
	FP    string   `json:"fp"` // the chat as it was indexed (recallFP)
	Hash  []uint64 `json:"hash"`
	Msg   []int    `json:"msg"`
	vecs  []float32
}

// recallIndex is the controller's set of chat vectors. Its mu is never held while taking another lock.
type recallIndex struct {
	mu     sync.Mutex
	chats  map[string]*recallVecs
	total  int // pieces in all
	loaded bool
	once   sync.Once
	kickCh chan struct{}
	warned string // the last indexing error logged, so a missing node is not logged every pass
}

func (ix *recallIndex) kicker() chan struct{} {
	ix.once.Do(func() { ix.kickCh = make(chan struct{}, 1) })
	return ix.kickCh
}

// kick asks for a pass soon (a search found unindexed chats, or someone turned recall on).
func (ix *recallIndex) kick() {
	select {
	case ix.kicker() <- struct{}{}:
	default:
	}
}

func (ix *recallIndex) get(id string) *recallVecs {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.chats[id]
}

func (ix *recallIndex) put(id string, rv *recallVecs) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.chats == nil {
		ix.chats = map[string]*recallVecs{}
	}
	if old := ix.chats[id]; old != nil {
		ix.total -= len(old.Hash)
	}
	ix.chats[id] = rv
	ix.total += len(rv.Hash)
}

func (ix *recallIndex) drop(id string) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	old := ix.chats[id]
	if old == nil {
		return false
	}
	ix.total -= len(old.Hash)
	delete(ix.chats, id)
	return true
}

func (c *Controller) recallFile(id string) string {
	return filepath.Join(c.chatsDir(), id+recallFileExt)
}

// recallForget deletes a chat's vectors (removeChat, and chats whose owner turned recall off).
func (c *Controller) recallForget(id string) {
	c.recallIx.drop(id)
	os.Remove(c.recallFile(id))
}

// recallFP identifies a chat's state (ch.mu held): a changed chat is indexed again.
func recallFP(ch *Chat) string {
	return fmt.Sprintf("%d|%d|%s", len(ch.Messages), ch.Updated.UnixNano(), ch.Title)
}

type recallChunk struct {
	msg  int
	text string
}

func recallHash(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

// recallChunks cuts a chat (ch.mu held) into pieces: the title, then each turn (a message of the person and the
// answers after it) cut to about recallIdxChunkChars. A long chat keeps its first and last pieces.
func recallChunks(ch *Chat) []recallChunk {
	var out []recallChunk
	if t := strings.TrimSpace(ch.Title); t != "" {
		out = append(out, recallChunk{-1, "Chat: " + t})
	}
	var turn strings.Builder
	start := -1
	flush := func() {
		if start >= 0 && turn.Len() > 0 {
			for _, p := range chunkText("", turn.String(), recallIdxChunkChars, 0) {
				out = append(out, recallChunk{start, p.Text})
			}
		}
		turn.Reset()
		start = -1
	}
	for i, m := range ch.Messages {
		if m.Text == "" || (m.Role != "user" && m.Role != "assistant") {
			continue
		}
		if m.Role == "user" {
			flush()
		}
		if start < 0 {
			start = i
		}
		who := "Person: "
		if m.Role == "assistant" {
			who = "Assistant: "
		}
		t := m.Text
		if r := []rune(t); len(r) > recallIdxMsgChars {
			t = string(r[:recallIdxMsgChars])
		}
		if turn.Len() > 0 {
			turn.WriteString("\n\n")
		}
		turn.WriteString(who + t)
	}
	flush()
	if len(out) > recallIdxMaxChunks {
		head := recallIdxMaxChunks / 2
		tail := recallIdxMaxChunks - head
		out = append(out[:head:head], out[len(out)-tail:]...)
	}
	return out
}

// saveRecall writes a chat's vectors: one line of JSON, then the numbers (little-endian float32).
func (c *Controller) saveRecall(id string, rv *recallVecs) error {
	h, err := json.Marshal(rv)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	b.Write(h)
	b.WriteByte('\n')
	nb := make([]byte, 4)
	for _, x := range rv.vecs {
		binary.LittleEndian.PutUint32(nb, math.Float32bits(x))
		b.Write(nb)
	}
	if err := os.MkdirAll(c.chatsDir(), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(c.recallFile(id), b.Bytes(), 0o600)
}

func readRecall(path string) (*recallVecs, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	i := bytes.IndexByte(b, '\n')
	if i < 0 {
		return nil, errors.New("no header")
	}
	rv := &recallVecs{}
	if err := json.Unmarshal(b[:i], rv); err != nil {
		return nil, err
	}
	body := b[i+1:]
	n := len(rv.Hash)
	if rv.Dim <= 0 || rv.Dim > 8192 || len(rv.Msg) != n || len(body) != 4*rv.Dim*n {
		return nil, errors.New("damaged")
	}
	rv.vecs = make([]float32, rv.Dim*n)
	for k := range rv.vecs {
		rv.vecs[k] = math.Float32frombits(binary.LittleEndian.Uint32(body[4*k:]))
	}
	return rv, nil
}

// recallLoad reads the saved vectors once, for chats that still exist; others are deleted.
func (c *Controller) recallLoad() {
	c.recallIx.mu.Lock()
	done := c.recallIx.loaded
	c.recallIx.loaded = true
	c.recallIx.mu.Unlock()
	if done {
		return
	}
	ents, _ := os.ReadDir(c.chatsDir())
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, recallFileExt) {
			continue
		}
		id := strings.TrimSuffix(name, recallFileExt)
		path := filepath.Join(c.chatsDir(), name)
		if c.getChat(id) == nil {
			os.Remove(path)
			continue
		}
		rv, err := readRecall(path)
		if err != nil {
			os.Remove(path)
			continue
		}
		c.recallIx.put(id, rv)
	}
}

// recallIndexLoop keeps the vectors up to date.
func (c *Controller) recallIndexLoop() {
	time.Sleep(3 * time.Minute) // after the chats are loaded and the nodes have joined
	for {
		ctx, cancel := context.WithTimeout(context.Background(), recallIdxPassTime)
		more := c.recallIndexPass(ctx)
		cancel()
		wait := recallIdxEvery
		if more {
			wait = time.Minute
		}
		select {
		case <-c.recallIx.kicker():
		case <-time.After(wait):
		}
	}
}

type recallMeta struct {
	ch      *Chat
	id      string
	owner   string
	fp      string
	updated time.Time
	ready   bool // settled: nothing on its way and quiet for recallIdxSettle
}

// recallIndexPass indexes the chats that changed; more is true when it stopped early with work left.
func (c *Controller) recallIndexPass(ctx context.Context) (more bool) {
	c.recallLoad()
	c.chatMu.Lock()
	all := make([]*Chat, 0, len(c.chats))
	for _, ch := range c.chats {
		all = append(all, ch)
	}
	c.chatMu.Unlock()
	now := time.Now()
	var metas []recallMeta
	for _, ch := range all {
		ch.mu.Lock()
		if !ch.deleted && len(ch.Messages) > 0 {
			metas = append(metas, recallMeta{ch: ch, id: ch.ID, owner: ch.Owner, fp: recallFP(ch), updated: ch.Updated,
				ready: ch.Busy == "" && now.Sub(ch.Updated) >= recallIdxSettle})
		}
		ch.mu.Unlock()
	}
	// Whose chats are indexed: only people with recall on (asked without any chat lock held).
	on := map[string]bool{}
	keep := map[string]bool{}
	var todo []recallMeta
	for _, m := range metas {
		o := ownerID(m.owner)
		v, seen := on[o]
		if !seen {
			v = c.chatRecallOn(o)
			on[o] = v
		}
		if !v {
			continue
		}
		keep[m.id] = true
		if rv := c.recallIx.get(m.id); m.ready && (rv == nil || rv.FP != m.fp) {
			todo = append(todo, m)
		}
	}
	c.recallIx.mu.Lock()
	var gone []string
	for id := range c.recallIx.chats {
		if !keep[id] {
			gone = append(gone, id)
		}
	}
	c.recallIx.mu.Unlock()
	for _, id := range gone {
		c.recallForget(id)
	}
	if len(todo) == 0 {
		return false
	}
	model, err := c.embedModel("")
	if err != nil {
		return false // words only until an embedding model is added
	}
	sort.Slice(todo, func(i, j int) bool { return todo[i].updated.After(todo[j].updated) })
	budget := recallIdxPassChunks
	for _, m := range todo {
		if ctx.Err() != nil {
			return true
		}
		m.ch.mu.Lock()
		if m.ch.deleted || m.ch.Busy != "" {
			m.ch.mu.Unlock()
			continue
		}
		fp := recallFP(m.ch)
		chunks := recallChunks(m.ch)
		m.ch.mu.Unlock()
		old := c.recallIx.get(m.id)
		reuse := map[uint64][]float32{}
		if old != nil && old.Model == model.Name {
			for k, h := range old.Hash {
				reuse[h] = old.vecs[k*old.Dim : (k+1)*old.Dim]
			}
		}
		hashes := make([]uint64, len(chunks))
		var missing []string
		for k, ck := range chunks {
			hashes[k] = recallHash(ck.text)
			if reuse[hashes[k]] == nil {
				missing = append(missing, ck.text)
			}
		}
		if len(missing) > budget && budget < recallIdxPassChunks {
			return true // the next pass goes on (a chat bigger than one pass still gets a pass to itself)
		}
		c.recallIx.mu.Lock()
		full := c.recallIx.total-lenHash(old)+len(chunks) > recallIdxMaxTotal
		c.recallIx.mu.Unlock()
		if full {
			continue // the oldest chats stay words-only
		}
		got := map[uint64][]float32{}
		dim := 0
		for k := range reuse {
			dim = len(reuse[k])
			break
		}
		for i := 0; i < len(missing); i += embedBatchTexts {
			batch := missing[i:min(i+embedBatchTexts, len(missing))]
			res, err := recallEmbedFn(c, ctx, "document", batch)
			if err != nil {
				c.recallWarn("chat search index: " + err.Error())
				return false
			}
			if res.Model != model.Name || len(res.Vectors) != len(batch) {
				return true // the default embedding model changed under us: start again
			}
			for j, v := range res.Vectors {
				if dim == 0 {
					dim = len(v)
				}
				if len(v) != dim {
					return false
				}
				got[recallHash(batch[j])] = v
			}
		}
		budget -= len(missing)
		rv := &recallVecs{Model: model.Name, Dim: dim, FP: fp, Hash: hashes, Msg: make([]int, len(chunks))}
		rv.vecs = make([]float32, 0, dim*len(chunks))
		for k, ck := range chunks {
			rv.Msg[k] = ck.msg
			v := reuse[hashes[k]]
			if v == nil {
				v = got[hashes[k]]
			}
			rv.vecs = append(rv.vecs, v...)
		}
		if len(chunks) == 0 || dim == 0 {
			continue
		}
		// Kept only while the chat is still there: removeChat marks it deleted under ch.mu and then removes the file.
		m.ch.mu.Lock()
		if !m.ch.deleted {
			if err := c.saveRecall(m.id, rv); err != nil {
				log.Printf("chat %s: search index not saved: %v", m.id, err)
			}
			c.recallIx.put(m.id, rv)
		}
		m.ch.mu.Unlock()
	}
	c.recallIx.mu.Lock()
	c.recallIx.warned = ""
	c.recallIx.mu.Unlock()
	return false
}

func lenHash(rv *recallVecs) int {
	if rv == nil {
		return 0
	}
	return len(rv.Hash)
}

func (c *Controller) recallWarn(msg string) {
	c.recallIx.mu.Lock()
	same := c.recallIx.warned == msg
	c.recallIx.warned = msg
	c.recallIx.mu.Unlock()
	if !same {
		log.Print(msg)
	}
}

// recallMeaningHit is how close a chat is to the question, and the message its closest piece starts at.
type recallMeaningHit struct {
	cos float32
	msg int
}

// recallMeaning scores the indexed chats against the question. A nil map means words only; why says why (for the
// model).
func (c *Controller) recallMeaning(ctx context.Context, query string) (hits map[string]recallMeaningHit, why string) {
	m, err := c.embedModel("")
	if err != nil {
		return nil, "no embedding model in the library"
	}
	c.recallLoad()
	c.recallIx.kick() // catch up with chats changed since the last pass
	c.recallIx.mu.Lock()
	n := 0
	for _, rv := range c.recallIx.chats {
		if rv.Model == m.Name {
			n++
		}
	}
	c.recallIx.mu.Unlock()
	if n == 0 {
		return nil, "the chats are not indexed for meaning yet"
	}
	qctx, cancel := context.WithTimeout(ctx, recallQueryWait)
	defer cancel()
	res, err := recallEmbedFn(c, qctx, "query", []string{query})
	if err != nil || len(res.Vectors) != 1 {
		if err == nil {
			err = errors.New("no vector")
		}
		return nil, "the embedding model could not be used (" + clip(err.Error(), 80) + ")"
	}
	q := res.Vectors[0]
	hits = map[string]recallMeaningHit{}
	c.recallIx.mu.Lock()
	defer c.recallIx.mu.Unlock()
	for id, rv := range c.recallIx.chats {
		if rv.Model != res.Model || rv.Dim != len(q) {
			continue
		}
		best := recallMeaningHit{cos: -2}
		for k := range rv.Hash {
			v := rv.vecs[k*rv.Dim : (k+1)*rv.Dim]
			var s float32
			for d, x := range q {
				s += x * v[d]
			}
			if s > best.cos {
				best = recallMeaningHit{s, rv.Msg[k]}
			}
		}
		if best.cos >= recallMinCos {
			hits[id] = best
		}
	}
	return hits, ""
}

// recallIndexed counts the chats that have vectors.
func (c *Controller) recallIndexed() int {
	c.recallIx.mu.Lock()
	defer c.recallIx.mu.Unlock()
	return len(c.recallIx.chats)
}
