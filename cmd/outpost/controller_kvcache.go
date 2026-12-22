package main

// Chat caches, controller side (the node side is node_kvcache.go).
//
// The controller keeps one random key and one random cache id per chat, in
// kvkeys.json in its data folder, and nowhere else: not in the chat's own
// file (which the browser reads) and never on a node's disk. A chat's
// request carries them to the node that answers it, when that node offers
// "kv.offload" and Settings allows chat caches.
//
// A chat gets a new key and id, and the nodes are told to delete the old
// file, when
//   - the chat is deleted (the key is simply gone);
//   - a prompt no longer continues the one before it because a message from
//     the person or the instructions changed or went away, so text someone
//     edited out does not stay in a file;
//   - the setting changes (every chat).
//
// Deleting the key is what makes a cache unreadable; the "kv.drop" message
// is tidying, and a node that was offline deletes leftovers by age.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	kvModeKeep    = "keep"    // until the chat is deleted (the default)
	kvModeSession = "session" // until the model unloads or the node restarts
	kvModeOff     = "off"
)

// normKVMode turns a typed setting into a mode, or "" when it is not one.
func normKVMode(s string) string {
	switch s {
	case "", kvModeKeep:
		return kvModeKeep
	case kvModeSession, kvModeOff:
		return s
	}
	return ""
}

// kvRec is one chat's cache identity.
type kvRec struct {
	ID  string `json:"id"`
	Key []byte `json:"key"`
	// Msgs marks each message of the last prompt sent for this chat (role and a
	// hash), to notice a prompt that no longer continues it.
	Msgs []string `json:"msgs,omitempty"`
}

func (c *Controller) kvKeysPath() string { return filepath.Join(c.dataDir, "kvkeys.json") }

// kvLoadLocked reads kvkeys.json once. c.kvMu must be held.
func (c *Controller) kvLoadLocked() {
	if c.kvRecs != nil {
		return
	}
	c.kvRecs = map[string]*kvRec{}
	b, err := os.ReadFile(c.kvKeysPath())
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		log.Printf("chat cache keys could not be read (%v); starting with none", explainErr(err))
		c.kvStale = true
		return
	}
	if err := json.Unmarshal(b, &c.kvRecs); err != nil {
		// Unreadable keys only cost speed: start again, and have the nodes delete what they hold.
		log.Printf("chat cache keys could not be read (%v); starting with none", explainErr(err))
		c.kvRecs = map[string]*kvRec{}
		c.kvStale = true
	}
}

func (c *Controller) kvSaveLocked() {
	b, _ := json.Marshal(c.kvRecs)
	tmp := c.kvKeysPath() + ".tmp"
	_ = os.Remove(tmp) // never reuse a leftover with other permissions
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("chat cache keys could not be saved: %v", explainErr(err))
		return
	}
	if err := os.Rename(tmp, c.kvKeysPath()); err != nil {
		log.Printf("chat cache keys could not be saved: %v", explainErr(err))
	}
}

func newKVRec() *kvRec {
	id, key := make([]byte, 16), make([]byte, kvKeyLen)
	if _, err := rand.Read(id); err != nil {
		return nil
	}
	if _, err := rand.Read(key); err != nil {
		return nil
	}
	return &kvRec{ID: hex.EncodeToString(id), Key: key}
}

// kvMarkLen is the length of one hash in a mark, in hex characters.
const kvMarkLen = 24

func kvHash(m ChatMessage, content string) string {
	h := sha256.New()
	h.Write([]byte(m.Role))
	h.Write([]byte{0})
	h.Write([]byte(content))
	h.Write([]byte{0})
	h.Write([]byte(m.ToolCallID))
	for _, tc := range m.ToolCalls {
		b, _ := json.Marshal(tc)
		h.Write(b)
	}
	for _, img := range m.Images {
		h.Write([]byte{0})
		h.Write([]byte(img))
	}
	return hex.EncodeToString(h.Sum(nil)[:kvMarkLen/2])
}

// kvMarks is the role and a hash of each message of a prompt. A message that
// Outpost added to for this one request (web search results after the
// person's question, see ChatMessage.own) carries a second hash, of the
// person's own part alone: the chat stores only that part, so the next prompt
// has the message without the addition.
func kvMarks(msgs []ChatMessage) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		role := "o"
		switch {
		case m.Role == "assistant", m.Role == "tool":
			role = "a" // the model's own turns and tool results
		case m.Role == "user" && m.Content == chatContinueAsk:
			role = "a" // Outpost's own "continue" after a cut-off answer; it is not kept in the chat
		case m.own < 0:
			role = "a" // Outpost's own question after an answer (memory); it is not kept in the chat
		}
		out[i] = role + kvHash(m, m.Content)
		if part, added := m.ownPart(); role == "o" && added {
			out[i] += kvHash(m, part)
		}
	}
	return out
}

// kvOwnPart is the hash of the person's own part of a marked message.
func kvOwnPart(mark string) string {
	if len(mark) >= 1+2*kvMarkLen {
		return mark[1+kvMarkLen : 1+2*kvMarkLen]
	}
	if len(mark) >= 1+kvMarkLen {
		return mark[1 : 1+kvMarkLen]
	}
	return ""
}

// kvContinues reports whether prompt next may keep the cache made for prompt
// prev. Everything the person or the instructions put into prev must still be
// there, unchanged and in place. Only the model's own turns and tool results
// at the point where the two part may differ: an answer that is asked for
// again, or the working messages of a tool loop that the stored chat words
// differently. A message of the person that Outpost added to (search results)
// may also differ, as long as the person's own part of it is the same and in
// the same place.
func kvContinues(prev, next []string) bool {
	k := 0
	for k < len(prev) && k < len(next) && prev[k] == next[k] {
		k++
	}
	for i := k; i < len(prev); i++ {
		m := prev[i]
		if len(m) == 0 {
			return false
		}
		if m[0] == 'a' {
			continue
		}
		if i >= len(next) || len(next[i]) == 0 || next[i][0] != m[0] {
			return false
		}
		if own := kvOwnPart(m); own == "" || own != kvOwnPart(next[i]) {
			return false
		}
	}
	return true
}

// kvNodes are the connected nodes that know chat caches.
func (c *Controller) kvNodes() []*nodeConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	var conns []*nodeConn
	for id, nc := range c.conns {
		if n := c.nodes[id]; n != nil && n.Hello != nil && slices.Contains(n.Hello.Features, kvFeatureName) {
			conns = append(conns, nc)
		}
	}
	return conns
}

func (c *Controller) kvSendDrop(d KVDrop) {
	if !d.All && len(d.IDs) == 0 {
		return
	}
	for _, nc := range c.kvNodes() {
		_ = nc.send("kv.drop", d)
	}
}

func (c *Controller) kvMode() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return normKVMode(c.settings.KVCache)
}

// withChatKV adds the chat's cache id and key to a request that node is about
// to answer, or returns the request unchanged when chat caches do not apply.
func (c *Controller) withChatKV(chatID, node string, spec InferenceSpec) InferenceSpec {
	return c.chatKV(chatID, node, spec, false)
}

// withChatKVSide is withChatKV for a request that rides on a chat without
// being part of it (the memory question after an answer). It uses the chat's
// cache only when its prompt continues the chat's last one, and otherwise
// runs without one: it never makes the chat start a new cache.
func (c *Controller) withChatKVSide(chatID, node string, spec InferenceSpec) InferenceSpec {
	return c.chatKV(chatID, node, spec, true)
}

func (c *Controller) chatKV(chatID, node string, spec InferenceSpec, side bool) InferenceSpec {
	spec.KV = nil
	mode := c.kvMode()
	if mode == kvModeOff || mode == "" || chatID == "" || c.getChat(chatID) == nil {
		return spec
	}
	c.mu.Lock()
	n := c.nodes[node]
	ok := n != nil && n.Hello != nil && slices.Contains(n.Hello.Features, kvFeatureName) && !c.engineLocked(node) // an attached server or vLLM has no slots to save
	c.mu.Unlock()
	if !ok {
		return spec
	}
	for _, m := range spec.Messages {
		if len(m.Images) > 0 {
			return spec // a vision model's cache cannot be saved
		}
	}
	marks := kvMarks(spec.Messages)
	var drop []string
	c.kvMu.Lock()
	c.kvLoadLocked()
	stale := c.kvStale
	c.kvStale = false
	rec := c.kvRecs[chatID]
	if side && (rec == nil || !kvContinues(rec.Msgs, marks)) {
		c.kvMu.Unlock()
		if stale {
			c.kvSendDrop(KVDrop{All: true})
		}
		return spec
	}
	if rec != nil && !kvContinues(rec.Msgs, marks) {
		drop = append(drop, rec.ID)
		rec = nil
	}
	changed := rec == nil || !slices.Equal(rec.Msgs, marks)
	if rec == nil {
		if rec = newKVRec(); rec == nil {
			delete(c.kvRecs, chatID)
			c.kvSaveLocked()
			c.kvMu.Unlock()
			c.kvSendDrop(KVDrop{IDs: drop})
			return spec
		}
		c.kvRecs[chatID] = rec
	}
	if changed {
		rec.Msgs = marks
		c.kvSaveLocked()
	}
	ref := &KVRef{ID: rec.ID, Key: slices.Clone(rec.Key), Session: mode == kvModeSession}
	c.kvMu.Unlock()
	// Sent before the request on the same connection, so the node forgets the
	// old cache before it sees the new id.
	if stale {
		c.kvSendDrop(KVDrop{All: true})
	}
	c.kvSendDrop(KVDrop{IDs: drop})
	ref.Reclaim = c.reclaimFor(node, "")
	spec.KV = ref
	return spec
}

// kvForgetChat deletes a chat's key (the chat was deleted) and has the nodes delete its file.
func (c *Controller) kvForgetChat(chatID string) {
	c.kvMu.Lock()
	c.kvLoadLocked()
	rec := c.kvRecs[chatID]
	if rec != nil {
		delete(c.kvRecs, chatID)
		c.kvSaveLocked()
	}
	c.kvMu.Unlock()
	if rec != nil {
		c.kvSendDrop(KVDrop{IDs: []string{rec.ID}})
	}
}

// kvForgetAll deletes every key (the setting changed) and has the nodes delete every file.
func (c *Controller) kvForgetAll() {
	c.kvMu.Lock()
	c.kvLoadLocked()
	c.kvRecs = map[string]*kvRec{}
	c.kvSaveLocked()
	c.kvMu.Unlock()
	c.kvSendDrop(KVDrop{All: true})
}

// kvReconcile deletes the keys of chats that no longer exist, whatever path
// removed them.
func (c *Controller) kvReconcile() {
	if c.kvMode() == kvModeOff {
		c.kvMu.Lock()
		c.kvLoadLocked()
		left := len(c.kvRecs)
		c.kvMu.Unlock()
		if left > 0 {
			c.kvForgetAll() // a request that was under way when the setting went off
		}
		return
	}
	c.kvMu.Lock()
	c.kvLoadLocked()
	var gone []string
	for chatID := range c.kvRecs {
		gone = append(gone, chatID)
	}
	c.kvMu.Unlock()
	for _, chatID := range gone {
		if c.getChat(chatID) == nil {
			c.kvForgetChat(chatID)
		}
	}
}

var kvReconcileEvery = time.Hour

func (c *Controller) kvLoop() {
	time.Sleep(2 * time.Minute) // after the chats are loaded
	for {
		c.kvReconcile()
		time.Sleep(kvReconcileEvery)
	}
}
