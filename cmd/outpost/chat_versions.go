package main

// Chat versions and instructions: edit a message and resend, regenerate an
// answer (on the same or another node), switch between the versions, branch a
// chat into a new one, and per-chat instructions added to the system prompt.
//
// Versions are kept on the first message of each version of the tail: when
// message i is edited or regenerated, the conversation from i on is stored in
// msgs[i].Alts of the new tail, and switching swaps the tails back. Nested
// versions inside a stored tail stay with it.

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// ChatAlt is another version of a chat from one message on.
type ChatAlt struct {
	Msgs []ChatMsg `json:"msgs"`
}

const (
	maxChatInstructions = 4000
	maxChatVersions     = 100 // per message; the oldest extra version is dropped beyond this
)

func clipChatInstructions(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxChatInstructions {
		s = string(r[:maxChatInstructions])
	}
	return s
}

// chatSystemPrompt is the system message for a chat with these instructions.
func (c *Controller) chatSystemPrompt(instructions, owner string) string {
	return c.chatSystemPromptIn(instructions, "", owner)
}

// chatSystemPromptIn is chatSystemPrompt with the memory facts of one project as well as the general ones.
func (c *Controller) chatSystemPromptIn(instructions, memScope, owner string) string {
	p := chatBase()
	instructions = strings.TrimSpace(instructions)
	// The person's own instructions (Settings → Defaults, else the cluster's) apply to every chat of theirs, read
	// when the prompt is built, so a change reaches old chats too. A chat made before this, which holds a copy of
	// them as its own instructions, gets them once.
	if own, _, _ := c.prefsFor(owner); strings.TrimSpace(own) != "" && strings.TrimSpace(own) != instructions {
		p += "\n\nFollow these standing instructions from the user in every chat:\n" + strings.TrimSpace(own)
	}
	if instructions != "" {
		p += "\n\nFollow these instructions from the user for this chat:\n" + instructions
	}
	return p + c.houseStylePrompt(owner, memScope) + c.memoryPrompt(owner, memScope)
}

// msgIndex finds a message by id in the current version of the chat.
func (ch *Chat) msgIndex(id string) int {
	for i, m := range ch.Messages {
		if m.ID == id {
			return i
		}
	}
	return -1
}

// cutTail removes messages i.. from the chat and returns all versions of the
// tail that starts at i (the current one at its Ver position) with their
// Alts cleared, ready to be stored on a new version: at the limit the oldest
// makes room for it.
func (ch *Chat) cutTail(i int) []ChatAlt {
	all := ch.cutVersions(i)
	if len(all) >= maxChatVersions {
		all = all[len(all)-maxChatVersions+1:]
	}
	return all
}

// cutVersions is cutTail with every version, for a change that adds none.
func (ch *Chat) cutVersions(i int) []ChatAlt {
	tail := append([]ChatMsg(nil), ch.Messages[i:]...)
	ch.Messages = ch.Messages[:i]
	others, ver := tail[0].Alts, tail[0].Ver
	tail[0].Alts, tail[0].Ver = nil, 0
	ver = min(max(ver, 0), len(others))
	all := make([]ChatAlt, 0, len(others)+1)
	all = append(all, others[:ver]...)
	all = append(all, ChatAlt{Msgs: tail})
	return append(all, others[ver:]...)
}

func (c *Controller) chatForChange(w http.ResponseWriter, r *http.Request, req any) *Chat {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return nil
	}
	if err := readJSONBody(w, r, req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return nil
	}
	return ch
}

// handleChatEdit replaces one of the user's messages with new text and answers
// again from there. The old text and everything after it stay as a version.
func (c *Controller) handleChatEdit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MsgID string `json:"msg_id"`
		Text  string `json:"text"`
		Node  string `json:"node"`
		Once  bool   `json:"once"` // Node is for this answer only
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" || utf8.RuneCountInString(text) > maxChatMsgChars {
		writeJSON(w, 400, map[string]string{"error": "type a message first (at most 32,000 characters)"})
		return
	}
	ch.mu.Lock()
	i := ch.msgIndex(req.MsgID)
	switch {
	case ch.Busy != "":
		ch.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "an answer is still being written: wait for it, or press Stop first"})
		return
	case i < 0 || ch.Messages[i].Role != "user":
		ch.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("message")})
		return
	}
	old := ch.Messages[i]
	all := ch.cutTail(i)
	// The skill picked for it stays, and so does the mark on text from outside: most of the text is still that text.
	// A clicked choice stays one for the same reason: a model wrote it, so it never becomes the person's typed order (markPicked).
	// Nor does what a script sent with a token.
	ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "user", Text: text, Images: old.Images, Docs: old.Docs, ReplyTo: old.ReplyTo,
		Skill: old.Skill, SkillName: old.SkillName, Outside: old.Outside, NotOwnURLs: old.notOwnURLs(), Edited: old.notWritten(), Picked: old.Picked, ByHand: c.byHand(r) && !old.Picked && (old.ByHand || old.Typed), At: time.Now(), Alts: all, Ver: len(all)})
	ch.pickNodeLocked(req.Node, req.Once)
	c.beginAnswerLocked(ch, nil, 0)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleChatRegenerate asks again for an answer (optionally on another node);
// the old answer and what followed it stay as a version.
func (c *Controller) handleChatRegenerate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MsgID string `json:"msg_id"`
		Node  string `json:"node"`
		Once  bool   `json:"once"` // Node is for this answer only
		Need  string `json:"need"` // coding | vision | general: answer for this need (Auto only)
		// Opinion: answer with the advisor's opinion on this answer (chat_opinion.go).
		Opinion bool `json:"opinion"`
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	ch.mu.Lock()
	i := ch.msgIndex(req.MsgID)
	switch {
	case ch.Busy != "":
		ch.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "an answer is still being written: wait for it, or press Stop first"})
		return
	case i < 1 || ch.Messages[i].Role != "assistant":
		ch.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("answer")})
		return
	case ch.Messages[i-1].Role != "user": // a project's research report, which follows the answer that started it
		ch.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this does not answer a message of yours directly, so it cannot be written again on its own: ask for it again in a new message"})
		return
	}
	var use *opinionUse
	if req.Opinion {
		m := ch.Messages[i]
		if m.Opinion == nil || m.Opinion.State != "done" {
			ch.mu.Unlock()
			writeJSON(w, 409, map[string]string{"error": "there is no second opinion on this answer yet"})
			return
		}
		use = &opinionUse{model: m.Opinion.Model, text: m.Opinion.Text, answer: firstNonEmpty(m.Text, m.Partial), outside: m.Outside || m.Opinion.Outside}
	}
	all := ch.cutTail(i)
	ch.useOpinion = use
	ch.pickNodeLocked(req.Node, req.Once)
	if validNeed(req.Need) {
		ch.needOverride = req.Need
	}
	c.beginAnswerLocked(ch, all, len(all))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleChatVersion shows another version of the conversation from a message on.
func (c *Controller) handleChatVersion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MsgID string `json:"msg_id"`
		Ver   int    `json:"ver"`
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	i := ch.msgIndex(req.MsgID)
	if ch.Busy != "" {
		writeJSON(w, 409, map[string]string{"error": "an answer is still being written: wait for it, or press Stop first"})
		return
	}
	if i < 0 || req.Ver < 0 || req.Ver > len(ch.Messages[i].Alts) {
		writeJSON(w, 404, map[string]string{"error": gone("version")})
		return
	}
	all := ch.cutVersions(i)
	tail := append([]ChatMsg(nil), all[req.Ver].Msgs...)
	tail[0].Alts = append(append([]ChatAlt(nil), all[:req.Ver]...), all[req.Ver+1:]...)
	tail[0].Ver = req.Ver
	ch.Messages = append(ch.Messages, tail...)
	ch.Updated = time.Now()
	ch.saveLocked()
	taskLive.changed("chat_" + ch.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleChatBranch starts a new chat with the conversation up to and including
// one message (current versions only), its images and instructions.
func (c *Controller) handleChatBranch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MsgID string `json:"msg_id"`
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	ch.mu.Lock()
	i := ch.msgIndex(req.MsgID)
	if i < 0 {
		ch.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("message")})
		return
	}
	now := time.Now()
	nc := &Chat{ID: newID("chat"), Owner: ch.Owner, Title: chatTitle("Branch: " + ch.Title), Node: ch.Node, Instructions: ch.Instructions, RunCode: ch.RunCode, RunCodeAuto: ch.RunCodeAuto, NetOpen: ch.NetOpen, Stashes: append([]string(nil), ch.Stashes...), GroupID: ch.GroupID, Created: now, Updated: now, dir: c.chatsDir()}
	// A branch stays what the chat was: a conversation of the same project (not a
	// thread: ParentID is left empty), an agent's chat (which gets no tools) and
	// with the same connectors.
	nc.ProjectID, nc.Agent, nc.Connectors = ch.ProjectID, ch.Agent, append([]string(nil), ch.Connectors...)
	var copyErr error
	copyAll := func(from, to string, names ...string) {
		for _, n := range names {
			if copyErr != nil || n == "" { // "": it was never kept
				continue
			}
			copyErr = copyChatFile(filepath.Join(from, n), filepath.Join(to, n))
		}
	}
	for _, m := range ch.Messages[:i+1] {
		m.Alts, m.Ver = nil, 0
		if m.Opinion.working() { // it is on its way to the other chat
			m.Opinion = nil
		}
		m.Runs = slices.Clone(m.Runs) // clearing the files of one chat must not reach the other (clearChatRuns)
		nc.Messages = append(nc.Messages, m)
		copyAll(ch.imagesDir(), nc.imagesDir(), m.Images...)
		for _, d := range m.Docs {
			copyAll(ch.docsDir(), nc.docsDir(), d.File, d.Orig)
		}
		for _, r := range m.Runs {
			for _, f := range r.Files {
				copyAll(ch.runsDir(), nc.runsDir(), f.File)
			}
		}
	}
	stopCutOffResearch(nc.Messages, "stopped: this research was still running when the chat was branched, and went on in the first chat")
	ch.mu.Unlock()
	dropFiles := func() {
		os.RemoveAll(nc.imagesDir())
		os.RemoveAll(nc.docsDir())
		os.RemoveAll(nc.runsDir())
	}
	if copyErr != nil { // without them the branch would look whole until someone opens a file, perhaps after the first chat is gone
		dropFiles()
		writeJSON(w, 507, map[string]string{"error": "the chat's files cannot be copied now, so no branch was made: " + explainErr(copyErr)})
		return
	}
	c.chatMu.Lock()
	if err := c.chatRoomLocked(nc.Owner, false); err != nil {
		c.chatMu.Unlock()
		dropFiles()
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	c.chats[nc.ID] = nc
	c.chatMu.Unlock()
	nc.mu.Lock()
	nc.saveLocked()
	nc.mu.Unlock()
	writeJSON(w, 200, map[string]string{"id": nc.ID})
}

// copyChatFile copies one of a chat's files to its branch. One that is no longer there (cleared runs) is no error.
func copyChatFile(from, to string) error {
	b, err := os.ReadFile(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(to, b, 0o600)
}

// handleChatInstructions sets this chat's instructions. "default": true also makes them the person's own
// instructions for every chat (the web UI no longer sends it; Settings → Defaults holds that box).
func (c *Controller) handleChatInstructions(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Instructions string `json:"instructions"`
		Default      bool   `json:"default"`
		// Was is the text the person started from; when another tab has saved a different one since, nothing is overwritten.
		Was *string `json:"was"`
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	text := clipChatInstructions(req.Instructions)
	ch.mu.Lock()
	if now := ch.Instructions; req.Was != nil && *req.Was != now && text != now {
		ch.mu.Unlock()
		writeTextChanged(w, "the instructions of this chat", now)
		return
	}
	ch.Instructions = text
	ch.saveLocked()
	ch.mu.Unlock()
	if req.Default {
		c.setChatInstrDefault(c.me(r).ID, text)
	}
	taskLive.changed("chat_" + ch.ID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
