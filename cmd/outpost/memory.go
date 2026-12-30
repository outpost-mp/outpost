package main

// Memory: short facts the owner wants every chat and project conversation to
// know ("Prefers Go and plain JavaScript"). Each is "everywhere" or for one
// project. They are added by hand in Settings → Memory or from a suggestion
// under an answer; nothing is saved without the owner's click. A suggestion is
// one small extra call on the node that just answered (never on a paid
// planner), at most a few tries per conversation until one is offered. The list
// lives in memory.json on the controller and is part of backups.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type Memory struct {
	ID      string    `json:"id"`
	Owner   string    `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin (users.go)
	Text    string    `json:"text"`
	Project string    `json:"project,omitempty"` // "" = everywhere
	Source  string    `json:"source,omitempty"`  // where it came from: "added by hand", a chat's title, "project chat"
	Created time.Time `json:"created"`
}

const (
	maxMemories      = 100
	maxMemoryChars   = 300
	maxMemoryTries   = 3 // answers per conversation that may ask for a suggestion
	memorySuggestOut = 80
)

type memoryStore struct {
	mu   sync.Mutex
	path string
	list []Memory
	done bool // loaded
}

var memories memoryStore

func (c *Controller) mem() *memoryStore {
	m := &memories
	m.mu.Lock()
	defer m.mu.Unlock()
	p := filepath.Join(c.dataDir, "memory.json")
	if !m.done || m.path != p { // tests use several data folders
		m.path, m.list, m.done = p, nil, true
		_ = c.loadList("memory", p, "", decodeInto(&m.list))
	}
	return m
}

func (m *memoryStore) saveLocked() error {
	b, _ := json.MarshalIndent(m.list, "", "  ")
	return writeFileAtomicTwice(m.path, b, 0o600)
}

func (m *memoryStore) all() []Memory {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Memory{}, m.list...)
}

// forScope returns the facts for a conversation: everywhere, plus the project's.
func (m *memoryStore) forScope(owner, project string) []string {
	var out []string
	for _, x := range m.all() {
		if !owns(ownerID(owner), x.Owner) {
			continue // facts are per person
		}
		if x.Project == "" || (project != "" && x.Project == project) {
			out = append(out, x.Text)
		}
	}
	return out
}

func cleanMemory(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, `"'“”`)
	return clipRunes(s, maxMemoryChars)
}

func (c *Controller) memoryOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.settings.MemoryOff
}

func (c *Controller) memorySuggestOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.settings.MemoryOff && !c.settings.MemorySuggestOff
}

// memoryPrompt is the block added to a system prompt, or "" when memory is
// off or empty.
func (c *Controller) memoryPrompt(owner, project string) string {
	if !c.memoryOn() {
		return ""
	}
	var facts []string
	for _, f := range c.mem().forScope(owner, project) {
		if _, style := styleNote(f); !style { // Style: notes go in the house style block (skills_background.go)
			facts = append(facts, f)
		}
	}
	if len(facts) == 0 {
		return ""
	}
	return "\n\nThings the owner asked you to remember (use them when they matter; do not repeat them back):\n- " + strings.Join(facts, "\n- ")
}

// taskMemory is the memory block for a task's planner: only tasks in a project
// get it (the facts for everywhere plus the project's own), the same block the
// project conversation starts with, so the project's Context tab is what its
// tasks are planned with.
func (c *Controller) taskMemory(t *Task) string {
	t.mu.Lock()
	project := t.ProjectID
	t.mu.Unlock()
	if project == "" {
		return ""
	}
	return c.memoryPrompt(t.Owner, project)
}

const memorySuggestSystem = `You help an assistant remember durable facts about its owner across conversations. Read the owner's messages below. If they state one lasting fact about themselves, their setup, their projects or how they want answers (for example "I use Go 1.26", "the home lab runs Gitea", "answer briefly"), reply with that fact as one short sentence in the third person ("Uses Go 1.26."). If the fact is about how they want answers written (length, format, units or tone), start it with "Style: " ("Style: Short answers, code first."). Do not suggest anything about this one question, temporary details, secrets, passwords, keys, or anything already in the list of known facts. If there is nothing worth remembering, reply with exactly NONE.`

// memoryOnChat turns the memory question into a continuation of the chat just
// answered (the same messages, the answer, then the question) instead of a
// separate prompt. A node has one prompt cache per slot, so a separate prompt
// would replace the chat's cached start and the next message would be read from
// scratch; as a continuation, the next message still shares the chat's prompt.
//
// hist is best the very prompt the answer was made from (with the search
// results or tool turns of that request), so the node reads nothing twice.
// The second result says whether the question now rides on the chat.
func memoryOnChat(spec InferenceSpec, hist []ChatMessage, answer string) (InferenceSpec, bool) {
	if len(spec.Messages) != 2 || spec.Messages[0].Content != memorySuggestSystem || len(hist) == 0 {
		return spec, false
	}
	msgs := append([]ChatMessage(nil), hist...)
	msgs = append(msgs, ChatMessage{Role: "assistant", Content: answer},
		ChatMessage{Role: "user", Content: spec.Messages[0].Content + "\n\n" + spec.Messages[1].Content, own: -1})
	spec.Messages = msgs
	return spec, true
}

// memRide remembers the models whose memory question cannot ride on a chat
// prompt that came with tool definitions: asked with the same definitions and
// tool use off, the node still read most of the prompt again, so that model's
// template leaves the definitions out and the two prompts part near the
// start. For those the question goes back to a prompt of its own. Kept in
// memory only; one slow question per model after a controller restart.
type memRide struct {
	mu   sync.Mutex
	bad  map[string]bool
	miss map[string]int // misses in a row; one can be another request that took the slot in between
}

// memRideMinTok: below this many prompt tokens a miss costs too little to judge by.
const memRideMinTok = 1000

func (r *memRide) ok(node, model string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.bad[node+"\x00"+model]
}

// note records what a ride reused: chatPrompt is the tokens of the chat prompt
// it continued, cached the tokens the node did not have to read again.
func (r *memRide) note(node, model string, chatPrompt, cached int) {
	if chatPrompt < memRideMinTok {
		return
	}
	k := node + "\x00" + model
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached >= chatPrompt/2 {
		delete(r.miss, k)
		return
	}
	if r.bad == nil {
		r.bad, r.miss = map[string]bool{}, map[string]int{}
	}
	if r.miss[k]++; r.miss[k] < 2 {
		return
	}
	if !r.bad[k] {
		r.bad[k] = true
		log.Printf("memory question: %s reused only %d of %d prompt tokens when it followed a chat with tools; it gets a prompt of its own on that node from now on", model, cached, chatPrompt)
	}
}

var memoryNoneRe = regexp.MustCompile(`(?i)^\W*none\W*$`)

// typedTexts are what the person typed in a conversation, for the memory question: nothing that a model or Outpost wrote,
// also when the person clicked or edited it.
func typedTexts(hist []ChatMessage) (own []string) {
	for _, m := range hist {
		if m.Role == "user" && !m.auto && !m.reported {
			own = append(own, firstNonEmpty(m.typed, m.Content))
		}
	}
	return own
}

// typedProjectTexts is typedTexts for a project's conversation.
func typedProjectTexts(hist []ProjectChatMsg) (own []string) {
	for _, m := range hist {
		if m.Role == "user" && m.Auto == "" && !m.Edited && !m.Picked {
			own = append(own, m.Text)
		}
	}
	return own
}

// suggestMemory asks the model for one fact from the owner's messages; "" when none.
func suggestMemory(ctx context.Context, infer inferFn, ownerTexts []string, known []string) string {
	if len(ownerTexts) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Known facts:\n")
	if len(known) == 0 {
		b.WriteString("(none)\n")
	}
	for _, k := range known {
		b.WriteString("- " + k + "\n")
	}
	b.WriteString("\nThe owner's messages (newest last):\n")
	start := max(0, len(ownerTexts)-6)
	for _, t := range ownerTexts[start:] {
		b.WriteString("- " + clip(strings.Join(strings.Fields(t), " "), 600) + "\n")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	out, err := infer(ctx, InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: memorySuggestSystem}, {Role: "user", Content: b.String()}},
		Params: InferenceParams{MaxTokens: memorySuggestOut, NoThink: true}}) // thinking would use up the short answer limit before the fact
	if err != nil || out == nil {
		return ""
	}
	s := cleanMemory(strings.SplitN(strings.TrimSpace(out.Text), "\n", 2)[0])
	s = strings.TrimSpace(strings.TrimPrefix(s, "- "))
	if len(s) < 8 || memoryNoneRe.MatchString(s) || strings.Contains(strings.ToLower(s), "nothing worth") {
		return ""
	}
	low := strings.ToLower(s)
	for _, k := range known {
		if strings.EqualFold(k, s) || strings.Contains(strings.ToLower(k), low) {
			return ""
		}
	}
	if echoesExample(s, ownerTexts[start:]) {
		return ""
	}
	return s
}

// memoryExampleRe finds what the examples in memorySuggestSystem are about. A small model can answer the memory
// question with one of them ("Uses Go 1.26.") whatever the chat was about.
var memoryExampleRe = regexp.MustCompile(`(?i)\bgo 1\.26\b|\bgitea\b|\bshort answers, code first\b`)

// echoesExample says whether a suggested fact is an example of the prompt's that the owner never wrote about.
func echoesExample(fact string, ownerTexts []string) bool {
	hit := memoryExampleRe.FindString(fact)
	if hit == "" {
		return false
	}
	owner := strings.ToLower(strings.Join(ownerTexts, "\n"))
	word := strings.Fields(strings.ToLower(hit))[0] // "go", "gitea" or "short"
	return !regexp.MustCompile(`\b`+word+`\b`).MatchString(owner) && !(word == "short" && strings.Contains(owner, "brief"))
}

// ---------- HTTP ----------

func (c *Controller) memoryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/memory", c.auth(c.handleListMemory))
	mux.HandleFunc("POST /api/memory", c.auth(c.handleAddMemory))
	mux.HandleFunc("POST /api/memory/{id}", c.auth(c.handleEditMemory))
	mux.HandleFunc("DELETE /api/memory/{id}", c.auth(c.handleDeleteMemory))
	mux.HandleFunc("POST /api/memory/suggestion", c.auth(c.handleMemorySuggestion))
}

func (c *Controller) handleListMemory(w http.ResponseWriter, r *http.Request) {
	me := c.me(r).ID
	list := []Memory{}
	for _, m := range c.mem().all() {
		if owns(me, m.Owner) {
			list = append(list, m)
		}
	}
	chars := 0
	for _, m := range list {
		chars += len(m.Text) + 3
	}
	style, on := c.bgText(bgHouseStyle) // the cluster's house style, which this person's Style: notes add to (skills_background.go)
	if !on {
		style = ""
	}
	writeJSON(w, 200, map[string]any{"memories": list, "tokens": (chars + 3) / 4, "house_style": style})
}

type memoryReq struct {
	Text    *string `json:"text"`
	Project *string `json:"project"`
	Source  string  `json:"source"`
	Was     *string `json:"was"` // the text the person started from (writeTextChanged)
}

func (c *Controller) readMemoryReq(w http.ResponseWriter, r *http.Request) (*memoryReq, bool) {
	var req memoryReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return nil, false
	}
	if req.Project != nil && *req.Project != "" && !c.canUseProject(c.me(r), *req.Project) {
		writeJSON(w, 400, map[string]string{"error": gone("project")})
		return nil, false
	}
	return &req, true
}

// addMemory saves one fact; it is used by the API and by "Remember".
func (c *Controller) addMemory(owner, text, project, source string) (Memory, int, error) {
	text = cleanMemory(text)
	if text == "" {
		return Memory{}, 400, fmt.Errorf("write the fact to remember")
	}
	m := c.mem()
	m.mu.Lock()
	defer m.mu.Unlock()
	mine := 0 // the limit is each person's own: one account must not fill memory for everyone
	for _, x := range m.list {
		if ownerID(x.Owner) == ownerID(owner) {
			mine++
		}
	}
	if mine >= maxMemories {
		return Memory{}, 400, fmt.Errorf("memory is full (%d facts); forget some first", maxMemories)
	}
	for _, x := range m.list {
		if strings.EqualFold(x.Text, text) && x.Project == project && ownerID(x.Owner) == ownerID(owner) {
			return x, 200, nil
		}
	}
	x := Memory{ID: newID("mem"), Owner: owner, Text: text, Project: project, Source: clip(source, 80), Created: time.Now()}
	m.list = append(m.list, x)
	if err := m.saveLocked(); err != nil {
		m.list = m.list[:len(m.list)-1]
		return Memory{}, 500, err
	}
	return x, 200, nil
}

func (c *Controller) handleAddMemory(w http.ResponseWriter, r *http.Request) {
	req, ok := c.readMemoryReq(w, r)
	if !ok {
		return
	}
	text, project := "", ""
	if req.Text != nil {
		text = *req.Text
	}
	if req.Project != nil {
		project = *req.Project
	}
	x, code, err := c.addMemory(c.me(r).ID, text, project, firstNonEmpty(req.Source, "added by hand"))
	if err != nil {
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	if project != "" {
		c.projectEvent(c.getProject(project), "memory", "A memory was saved for this project.") // not its text: memory is per person, everyone with the project reads its events, and they outlive a deleted memory
	}
	writeJSON(w, 200, x)
}

func (c *Controller) handleEditMemory(w http.ResponseWriter, r *http.Request) {
	req, ok := c.readMemoryReq(w, r)
	if !ok {
		return
	}
	m := c.mem()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.list {
		if m.list[i].ID != r.PathValue("id") {
			continue
		}
		was := m.list[i]
		if req.Text != nil {
			t := cleanMemory(*req.Text)
			if t == "" {
				writeJSON(w, 400, map[string]string{"error": "the fact is empty; use Forget to remove it"})
				return
			}
			if req.Was != nil && *req.Was != was.Text && t != was.Text {
				writeTextChanged(w, "this fact", was.Text)
				return
			}
			m.list[i].Text = t
		}
		if req.Project != nil {
			m.list[i].Project = *req.Project
		}
		if err := m.saveLocked(); err != nil {
			m.list[i] = was
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, m.list[i])
		return
	}
	writeJSON(w, 404, map[string]string{"error": gone("memory")})
}

func (c *Controller) handleDeleteMemory(w http.ResponseWriter, r *http.Request) {
	m := c.mem()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.list {
		if m.list[i].ID == r.PathValue("id") {
			was := m.list[i]
			m.list = slices.Delete(m.list, i, i+1)
			if err := m.saveLocked(); err != nil {
				m.list = slices.Insert(m.list, i, was)
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]bool{"ok": true})
			return
		}
	}
	writeJSON(w, 404, map[string]string{"error": gone("memory")})
}

// handleMemorySuggestion answers a suggestion under a chat or project answer:
// with text it is remembered (edited first or not), without it is dismissed.
// Either way the suggestion leaves the message.
func (c *Controller) handleMemorySuggestion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Chat    string `json:"chat"`
		Project string `json:"project"`
		Msg     string `json:"msg"`
		Text    string `json:"text"`
		Target  string `json:"target"` // "" memory, "instructions" (a rule from a 👎 note, chat_react.go)
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	source := ""
	clearCard := func() {} // takes the suggestion off the message; called once the fact is saved, so a failed save does not lose it
	var rulesChat *Chat
	switch {
	case req.Chat != "":
		ch := c.getChat(req.Chat)
		if ch == nil || !owns(c.me(r).ID, ch.Owner) {
			writeJSON(w, 404, map[string]string{"error": gone("chat")})
			return
		}
		if c.projectLost(c.me(r).ID, c.itemProject("chat", ch.ID)) { // the fact would be kept for a project they can no longer open
			writeJSON(w, 403, map[string]string{"error": msgProjectLost})
			return
		}
		rulesChat = ch
		clearCard = func() {
			ch.mu.Lock()
			found := false
			for i := range ch.Messages {
				if ch.Messages[i].ID == req.Msg {
					ch.Messages[i].Suggest, ch.Messages[i].SuggestRule, found = "", false, true
				}
			}
			if found {
				ch.saveLocked()
			}
			ch.mu.Unlock()
			taskLive.changed("chat_" + ch.ID)
		}
		ch.mu.Lock()
		source = "from \"" + ch.Title + "\""
		if ch.ProjectID != "" && req.Project == "" && c.getProject(ch.ProjectID) != nil {
			req.Project = ch.ProjectID // a project conversation's fact is kept for that project
		}
		ch.mu.Unlock()
	case req.Project != "":
		p := c.getProject(req.Project)
		if p == nil || c.projectAccess(c.me(r).ID, p) == "" {
			writeJSON(w, 404, map[string]string{"error": gone("project")})
			return
		}
		// The suggestion is on a message of the person's project conversation chat.
		if ch := c.projectConvChatFor(p, c.me(r).ID, false); ch != nil {
			clearCard = func() {
				ch.mu.Lock()
				for i := range ch.Messages {
					if ch.Messages[i].ID == req.Msg {
						ch.Messages[i].Suggest = ""
					}
				}
				ch.saveLocked()
				ch.mu.Unlock()
				taskLive.changed("chat_" + ch.ID)
			}
		}
		source = "from the project chat"
	default:
		writeJSON(w, 400, map[string]string{"error": "name the chat or project"})
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		clearCard()
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if req.Target == "instructions" && rulesChat != nil {
		// A project's instructions are everyone's: the same access as editing them on the project page.
		if p := c.getProject(rulesChat.ProjectID); rulesChat.ProjectID != "" && p != nil && accessRank[c.projectAccess(c.me(r).ID, p)] < accessRank[shareEdit] {
			writeJSON(w, 403, map[string]string{"error": "you can use this project but not change its instructions: ask its owner for Can edit, or save the rule to memory instead"})
			return
		}
		p := c.getProject(rulesChat.ProjectID)
		where, err := c.addRuleToInstructions(rulesChat, req.Text, p != nil && c.ownerByHand(r, p))
		if err != nil {
			code := 500
			if errors.Is(err, errInstructionsFull) {
				code = 400
			}
			writeJSON(w, code, map[string]string{"error": err.Error()})
			return
		}
		clearCard()
		writeJSON(w, 200, map[string]string{"where": where})
		return
	}
	x, code, err := c.addMemory(c.me(r).ID, req.Text, req.Project, source)
	if err != nil {
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	clearCard()
	log.Printf("memory: remembered %s (%s)", x.ID, source) // by id: the log outlives a memory that is deleted
	writeJSON(w, 200, x)
}
