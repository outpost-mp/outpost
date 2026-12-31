package main

// Context-aware model switching for chat ("Auto" in the chat picker).
//
// For each message, chat works out what it needs (coding, vision or general).
// It uses a loaded model that suits it. If none does, and a node allows it
// (NodeRec.ChatSwitch), it loads one: first a model already on that node's
// disk, then a download, and only when space is short it removes models, one
// of each type kept. A download and any removal are put to the user first, with
// a countdown (chatPrompt). Removals and big downloads never go ahead on a
// timeout alone; chat then answers with whatever is loaded.
//
// planChatLoadWith, pickEvictions and classifyNeed are pure or nearly so, so they
// can be tested without a cluster.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"
)

// What a message needs from the model.
const (
	needGeneral = "general"
	needCoding  = "coding"
	needVision  = "vision"
)

// Limits, fixed (not settings) in the first version; tests shorten the timings.
var (
	chatAskDownload   = 10 * time.Second // download only, nothing removed: goes ahead when nobody answers
	chatAskOther      = 30 * time.Second // anything else: falls back to the loaded model when nobody answers
	chatSwitchGuard   = 24 * time.Hour   // a model used or fetched this recently is never removed
	chatSwitchCool    = 10 * time.Minute // a node whose model chat switched is left alone this long
	chatLoadTimeout   = 40 * time.Minute // download and load
	chatRemoveTimeout = 2 * time.Minute
)

const (
	chatAutoGoBytes   = 20 << 30 // a download this big or bigger always needs a click
	chatMaxRemovals   = 2        // models removed for one message
	chatRemovalsToday = 3        // removals per node per day
)

var (
	// Words that people also use outside code (class, import, package, return, let, exception) count only where they
	// look like code: "let me know when the package arrives" made a cluster load a coding model.
	needCodeRe = regexp.MustCompile("(?i)```|\\b(func|def|struct|select\\s+.+\\s+from|stack trace|traceback|segfault|compile[rd]?|refactor|unit tests?|regex|goroutine|null pointer|syntax error|bug|debug|function|script|algorithm|api endpoint|dockerfile|git (rebase|merge|commit)|python|javascript|typescript|golang|java|kotlin|php|sql|bash|(throws|raises|catch|unhandled) (an? |the )?exception)\\b|#include\\b|\\bc\\+\\+|\\b(let|const|var)\\s+\\w+\\s*(:\\s*\\w+\\s*)?=|\\bclass\\s+\\w+\\s*(\\([\\w., ]*\\)\\s*:|\\{|:\\s*\\n)|\\breturn\\b[^\\n]*;|(?m:^\\s*(import|package)\\s+[\\w.\"']+;?\\s*$)|\\.(go|py|js|ts|tsx|jsx|rs|java|kt|c|cc|cpp|h|hpp|cs|rb|php|sh|sql|html|css|json|ya?ml|toml)\\b")
	// A program among the attached files.
	needCodeDocRe = regexp.MustCompile(`(?i)\.(go|py|js|ts|tsx|jsx|rs|java|kt|c|cc|cpp|h|hpp|cs|rb|php|sh|sql)$`)
)

// classifyNeed says what the last user message needs: vision when an image is
// in the conversation, coding when it looks like code work, otherwise general.
func classifyNeed(hist []ChatMessage) string {
	for _, m := range hist {
		if len(m.Images) > 0 {
			return needVision
		}
	}
	for i := len(hist) - 1; i >= 0; i-- {
		if hist[i].Role == "user" {
			// What was typed: a document, a quoted answer or a page in the message says nothing about the question.
			if hist[i].codeDoc || needCodeRe.MatchString(firstNonEmpty(hist[i].typed, hist[i].Content)) {
				return needCoding
			}
			break
		}
	}
	return needGeneral
}

func validNeed(s string) bool { return s == needGeneral || s == needCoding || s == needVision }

// modelSuitsLocked says whether a model can answer a need. A model that is both
// coding and vision (Qwen3.6) suits both. A model of unknown kind (a custom
// upload) is trusted for coding and general work, never for vision.
// c.mu must be held.
func (c *Controller) modelSuitsLocked(need, name string) bool {
	if isAuxName(name) || c.manualOnlyLocked(name) {
		return false
	}
	vision := false
	if m := c.models[name]; m != nil && m.hasVision() {
		vision = true
	}
	ce := catalogEntry(name)
	if ce != nil && ce.MMProj != "" {
		vision = true
	}
	switch need {
	case needVision:
		return vision
	case needCoding:
		return ce == nil || ce.Coding
	}
	return true
}

// modelMayServeLocked says whether a model that a person chose for a role can do its work. Coding takes any chat model:
// what the catalog calls a coding model only steers the best fit. c.mu must be held.
func (c *Controller) modelMayServeLocked(need, name string) bool {
	if need == needCoding {
		return !isAuxName(name) && !c.manualOnlyLocked(name)
	}
	return c.modelSuitsLocked(need, name)
}

// servesNeedLocked says whether a loaded model answers a need: it suits it, or it is the role's chosen model or a fallback.
// c.mu must be held.
func (c *Controller) servesNeedLocked(cfg RoleCfg, need, loaded string) bool {
	if loaded == "" {
		return false
	}
	serves, _ := c.roleServesLocked(cfg, need, loaded)
	return serves || c.modelSuitsLocked(need, loaded)
}

// modelKindLocked is a model's type: vision, coding, general, or "" when the
// controller cannot tell. c.mu must be held.
func (c *Controller) modelKindLocked(name string) string {
	kind := nameKind(name)
	m := c.models[name]
	if m != nil {
		kind = m.kind()
	}
	if kind == kindSpeech || kind == kindRerank || kind == kindDecision {
		return ""
	}
	if m != nil && m.hasVision() {
		return needVision
	}
	if ce := catalogEntry(name); ce != nil {
		switch {
		case ce.MMProj != "":
			return needVision
		case ce.Coding:
			return needCoding
		}
		return needGeneral
	}
	return ""
}

// chatSwitchState is what switching remembers between messages (in memory only).
type chatSwitchState struct {
	mu       sync.Mutex
	used     map[string]time.Time   // node|model: last use or load
	removals map[string][]time.Time // node: removals made for chat
	switched map[string]time.Time   // node: last switch made for chat
	prompts  map[string]openCard    // chat id: the open card, waiting for an answer
}

func (s *chatSwitchState) touch(node, model string) {
	if model == "" {
		return
	}
	s.mu.Lock()
	if s.used == nil {
		s.used = map[string]time.Time{}
	}
	s.used[node+"|"+model] = time.Now()
	s.mu.Unlock()
}

func (s *chatSwitchState) lastUsed(node, model string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used[node+"|"+model]
}

func (s *chatSwitchState) removalsSince(node string, d time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, t := range s.removals[node] {
		if time.Since(t) < d {
			n++
		}
	}
	return n
}

func (s *chatSwitchState) noteRemoval(node string) {
	s.mu.Lock()
	if s.removals == nil {
		s.removals = map[string][]time.Time{}
	}
	s.removals[node] = append(s.removals[node], time.Now())
	s.mu.Unlock()
}

func (s *chatSwitchState) noteSwitch(node string) {
	s.mu.Lock()
	if s.switched == nil {
		s.switched = map[string]time.Time{}
	}
	s.switched[node] = time.Now()
	s.mu.Unlock()
}

func (s *chatSwitchState) switchedAt(node string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.switched[node]
}

// ---- eviction ----

// evictCand is a model on a node that might be removed to make room.
type evictCand struct {
	Name        string    `json:"name"`
	Label       string    `json:"label,omitempty"`
	Kind        string    `json:"kind"`
	Bytes       int64     `json:"bytes"`
	Restorable  bool      `json:"restorable,omitempty"` // the controller holds a copy: cheap to copy back
	Protected   bool      `json:"-"`                    // loaded, used lately, in use, or of unknown type
	Last        time.Time `json:"-"`
	CountedOnly bool      `json:"-"` // counts toward "one of each type" but is never offered
}

// pickEvictions chooses the models to remove so that need bytes fit in free.
// It takes from the type with the most models first, never the last of a type,
// never a protected model, and at most maxRm models. Among equals it prefers
// models the controller can copy back, then the least recently used. ok is false
// when that is not enough (nothing is then to be removed).
func pickEvictions(cands []evictCand, need, free int64, maxRm int) (rm []evictCand, ok bool) {
	short := need - free
	if short <= 0 {
		return nil, true
	}
	count := map[string]int{}
	for _, c := range cands {
		count[c.Kind]++
	}
	taken := map[string]bool{}
	for len(rm) < maxRm && short > 0 {
		best := -1
		for i, c := range cands {
			if taken[c.Name] || c.Protected || c.CountedOnly || c.Kind == "" || count[c.Kind] < 2 {
				continue
			}
			if best < 0 || evictBefore(c, cands[best], count) {
				best = i
			}
		}
		if best < 0 {
			return nil, false
		}
		c := cands[best]
		taken[c.Name] = true
		count[c.Kind]--
		short -= c.Bytes
		rm = append(rm, c)
	}
	if short > 0 {
		return nil, false
	}
	return rm, true
}

func evictBefore(a, b evictCand, count map[string]int) bool {
	if count[a.Kind] != count[b.Kind] {
		return count[a.Kind] > count[b.Kind]
	}
	if a.Restorable != b.Restorable {
		return a.Restorable
	}
	if !a.Last.Equal(b.Last) {
		return a.Last.Before(b.Last)
	}
	if a.Bytes != b.Bytes {
		return a.Bytes > b.Bytes
	}
	return a.Name < b.Name
}

// ---- planning ----

// chatLoadPlan is what chat would do on one node to get a model for a need.
type chatLoadPlan struct {
	Node     string      `json:"node"`
	NodeName string      `json:"node_name"`
	Model    string      `json:"model"`
	Label    string      `json:"label"`
	Bytes    int64       `json:"bytes"`
	Download bool        `json:"download"` // false: already on the node's disk
	Removals []evictCand `json:"removals,omitempty"`
	Prev     string      `json:"-"` // the model loaded now, replaced by the load
	Why      string      `json:"-"` // for the placement log
	Ctx      int         `json:"-"` // context to load it with; 0 = the library's
	class    int         // 0 on disk, 1 download, 2 download with removals
	failed   time.Time   // when the model last failed to load there; zero: it did not (failedThereLocked)
	borrow   bool        // no person chose this node: a model it runs comes back when this one is left alone (place_rules.go)
	byPerson bool        // a person chose this node and model (Pick best, "load X" in a chat): it counts as their Load
	since    int         // the node's count of a person's changes when this was planned, plus one; 0: taken when the load starts
	replaces bool        // the node has another file under the model's name, which goes first (only for a load by hand)
}

// freeForModelsLocked is how much more the node may store: the smaller of the
// disk's free space and what its storage limit leaves. c.mu must be held.
func (c *Controller) freeForModelsLocked(id string, n *NodeRec) int64 {
	free := int64(0)
	if n.Hello != nil {
		free = int64(n.Hello.ModelsFreeBytes)
	}
	if room, _, limited := c.storageRoom(id, n); limited {
		free = min(free, room)
	}
	return free
}

// whyNoOptIn is planChatLoadWith's reason when no node has chat switching turned on.
const whyNoOptIn = "no node allows chat to switch models (set Model control to Automatic for a node on the Nodes page)"

// noBuildYet is planOnNodeFilter's reason for a node that cannot run any model yet.
const noBuildYet = "the node has no llama.cpp build yet"

// planChatLoadWith finds the cheapest way to get a model for need onto an allowed,
// idle node, or says why it cannot. c.mu must not be held. ignoreOptIn also considers nodes that have
// not allowed switching, to show what turning it on would do (the "Allow" prompt). Nothing is changed by planning.
func (c *Controller) planChatLoadWith(need string, ignoreOptIn bool) (*chatLoadPlan, string) {
	return c.planChatLoadFor(need, "", false, ignoreOptIn)
}

// planChatLoadFor is planChatLoadWith for one named model (only != "": a role's
// pinned model, or with anyKind a fallback, which need not suit need), or the best fit ("").
func (c *Controller) planChatLoadFor(need, only string, anyKind, ignoreOptIn bool) (*chatLoadPlan, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	helpers := c.helperNodesLocked()
	var best *chatLoadPlan
	why := whyNoOptIn
	if ignoreOptIn {
		why = "no online node can load a model for this"
	}
	for id, n := range c.nodes {
		if (!n.chatSwitchOn() && !ignoreOptIn) || c.peekLiveLocked(id).conn == nil || n.Hello == nil {
			continue
		}
		hb := c.peekLiveLocked(id).hb
		l := c.nodeLookLocked(id, helpers, now) // the rules are in place_rules.go
		if !l.known || l.pooled || l.wait() != "" {
			why = "the nodes that allow switching are busy"
			continue
		}
		if l.engine {
			continue // its owner's model server answers there, or a vLLM model that was loaded by hand
		}
		if ok, _ := l.mayLose(placeSwitch, false); !ok {
			why = "chat switched a model on the node that allows it a moment ago"
			continue
		}
		p, w := c.planOnNodeFilter(id, n, hb, need, only, anyKind && only != "", false)
		if p == nil {
			why = w
			continue
		}
		p.borrow = true // no person chose this node: what it runs comes back afterwards
		p.since = c.peekLiveLocked(p.Node).hand + 1
		if best == nil || p.class < best.class || (p.class == best.class && p.Bytes < best.Bytes) {
			best = p
		}
	}
	if best == nil {
		return nil, why
	}
	return best, ""
}

// planOnNodeFilter plans one node, for one named model (only != "") and,
// with anyKind, without asking that it suits a need. byHand: a person named the
// node, so another file there under the model's name may be replaced. c.mu must be held.
func (c *Controller) planOnNodeFilter(id string, n *NodeRec, hb *Heartbeat, need, only string, anyKind, byHand bool) (*chatLoadPlan, string) {
	if !byHand && c.manualOnlyLocked(only) {
		return nil, manualOnlyWhy
	}
	opts, buildOK := c.loadOptionsFor(id, 3)
	if !buildOK {
		return nil, noBuildYet
	}
	var cands []LoadOption
	other := false
	for _, o := range opts {
		if o.Fit == fitNo || (only != "" && o.Name != only) {
			if o.Name == only && o.BuildNote != "" {
				return nil, "it " + o.BuildNote
			}
			continue
		}
		if !byHand && c.manualOnlyLocked(o.Name) {
			continue
		}
		// A model whose pictures do not work there does not answer a message with a picture.
		if need == needVision && (o.BuildNote != "" || c.noPicturesLocked(id, o.Name)) {
			continue
		}
		switch {
		case anyKind:
		case only != "": // a role's own model
			if !c.modelMayServeLocked(need, o.Name) {
				continue
			}
		case !c.modelSuitsLocked(need, o.Name), need == needCoding && catalogEntry(o.Name) == nil: // no guessing at unknown models
			continue
		}
		if o.other && !byHand {
			other = true
			continue
		}
		cands = append(cands, o)
	}
	if len(cands) == 0 && other {
		return nil, holdsOther
	}
	if len(cands) == 0 {
		return nil, fmt.Sprintf("no %s model fits that node", need)
	}
	free := c.freeForModelsLocked(id, n)
	rank := func(o LoadOption) int {
		if o.Rank > 0 {
			return o.Rank
		}
		return 100
	}
	sort.SliceStable(cands, func(a, b int) bool {
		x, y := cands[a], cands[b]
		if x.OnNode != y.OnNode {
			return x.OnNode
		}
		fx, fy := x.OnNode || x.Bytes <= free, y.OnNode || y.Bytes <= free
		if fx != fy {
			return fx
		}
		if rank(x) != rank(y) {
			return rank(x) < rank(y)
		}
		return x.Bytes > y.Bytes
	})
	ev := c.evictCandsLocked(id, n, hb)
	removalsLeft := chatRemovalsToday - c.chatSw.removalsSince(id, 24*time.Hour)
	for _, o := range cands {
		p := &chatLoadPlan{Node: id, NodeName: c.nodeLabelLocked(id), Model: o.Name, Label: firstNonEmpty(o.Label, o.Name), Bytes: o.Bytes, Prev: hb.LoadedModel}
		switch {
		case o.other:
			p.Download, p.class, p.replaces = true, 1, true
			return p, ""
		case o.OnNode:
			return p, ""
		case o.Bytes <= free:
			p.Download, p.class = true, 1
			return p, ""
		case removalsLeft <= 0:
			continue
		}
		rm, ok := pickEvictions(ev, o.Bytes, free, min(chatMaxRemovals, removalsLeft))
		if ok {
			p.Download, p.class, p.Removals = true, 2, rm
			return p, ""
		}
	}
	return nil, fmt.Sprintf("not enough room for a %s model, and nothing can be removed without losing the last of a type or a model in use", need)
}

// evictCandsLocked lists the models on a node for pickEvictions. c.mu must be held.
func (c *Controller) evictCandsLocked(id string, n *NodeRec, hb *Heartbeat) []evictCand {
	var out []evictCand
	use := c.useStore() // its times survive a restart of the controller
	keep := n.keptModels()
	for _, sm := range n.Hello.Models {
		m := c.models[sm.Name]
		kind := c.modelKindLocked(sm.Name)
		ec := evictCand{Name: sm.Name, Kind: kind, Bytes: sm.Bytes, Last: c.chatSw.lastUsed(id, sm.Name)}
		if t := use.lastOn(id, sm.Name); t.After(ec.Last) {
			ec.Last = t
		}
		if m != nil {
			ec.Label = m.Label
			ec.Restorable = m.Storage != "direct" && m.Status == "ready"
		}
		switch {
		case m == nil, kind == "", hb != nil && sm.Name == hb.LoadedModel:
			ec.Protected = true // unknown to the controller, unknown type, or in use
		case m.Pinned, keep[sm.Name]:
			ec.Protected = true // pinned by a person (it may be the only copy), or what the node loads or goes back to
		case time.Since(ec.Last) < chatSwitchGuard:
			ec.Protected = true
		}
		out = append(out, ec)
	}
	return out
}

// ---- the prompt ----

// ChatPrompt is the question or progress line chat shows while it gets a model.
type ChatPrompt struct {
	State    string      `json:"state"` // ask | allow | working
	Need     string      `json:"need"`
	Node     string      `json:"node"`
	NodeName string      `json:"node_name"`
	Model    string      `json:"model"`
	Label    string      `json:"label"`
	Bytes    int64       `json:"bytes"`
	Download bool        `json:"download"`
	Removals []evictCand `json:"removals,omitempty"`
	Seconds  int         `json:"seconds,omitempty"` // countdown length
	Deadline int64       `json:"deadline_ms,omitempty"`
	AutoGo   bool        `json:"auto_go,omitempty"` // goes ahead when the countdown ends (else falls back)
	Loaded   string      `json:"loaded,omitempty"`  // the loaded model that would answer instead
	Text     string      `json:"text,omitempty"`
	// State "action" (cluster_tools.go): a chat tool wants to change the cluster and waits for yes, no or always.
	ID    string `json:"id,omitempty"` // must come back with the answer, so a late click on an old card cannot approve a new one
	Kind  string `json:"kind,omitempty"`
	Title string `json:"title,omitempty"`
	What  string `json:"what,omitempty"`
	Quote string `json:"quote,omitempty"`
	Note  string `json:"note,omitempty"`
	// NoAlways: the card offers no Always allow (save_skill); an "always" answer is taken as a plain yes and never remembered.
	NoAlways bool `json:"no_always,omitempty"`
	// AlwaysTitle says what Always allow would cover, where that is not the whole kind of action.
	AlwaysTitle string `json:"always_title,omitempty"`
}

func (c *Controller) setChatPrompt(chatID string, p *ChatPrompt) {
	ch := c.getChat(chatID)
	if ch == nil {
		return
	}
	ch.mu.Lock()
	ch.Prompt = p
	ch.mu.Unlock()
	taskLive.changed("chat_" + chatID)
}

// loadedFallback is the name of a loaded and ready model that Auto may use, or "".
func (c *Controller) loadedFallback() string {
	for _, id := range c.autoNodes() {
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		c.mu.Unlock()
		if hb != nil && hb.LoadedModel != "" {
			return hb.LoadedModel
		}
	}
	return ""
}

// chatSwitch decides, for one "Auto" message, whether to load a model first.
// It returns the need to tag the answer with, a note to add to it, and a
// finished answer when the user cancelled. It does nothing for a pinned node
// or model, or when the chat page is not the asker.
func (c *Controller) chatSwitch(ctx context.Context, chatID, pref string, hist []ChatMessage) (need, note string, abort *ChatMsg) {
	chosen := ""
	ch := c.getChat(chatID)
	if ch != nil {
		ch.mu.Lock()
		chosen, ch.needOverride = ch.needOverride, "" // for this answer only, also when a pinned node does not need it
		ch.mu.Unlock()
	}
	if pref != "" && pref != "auto" {
		return "", "", nil
	}
	need = firstNonEmpty(chosen, classifyNeed(hist))
	if ch == nil {
		return need, "", nil
	}
	if need == needGeneral {
		return need, "", nil
	}
	mode := placementMode(c.currentSettings())
	if mode == placeLoaded {
		return need, "", nil // Placement is "Loaded only": whatever is loaded answers
	}
	c.mu.Lock()
	cfg := c.roleCfgLocked(needRole(need))
	c.mu.Unlock()
	for _, id := range c.workerNodes() {
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		ok := hb != nil && c.servesNeedLocked(cfg, need, hb.LoadedModel) && !(need == needVision && c.noPicturesLocked(id, hb.LoadedModel))
		c.mu.Unlock()
		if ok {
			return need, "", nil // a suitable model is loaded: nothing to do
		}
	}
	// Turning switching on for a node, and removing models to make room, change the cluster for everyone:
	// only an admin's chat may do either. Other people's chats still switch among what an admin allowed.
	c.mu.Lock()
	admin := c.ownerIsAdminLocked(ch.Owner)
	c.mu.Unlock()
	// The role's pinned model (or the best fit), then its fallbacks (roleChain).
	chain := roleChain(cfg)
	plan, why := c.planChatLoadFor(need, cfg.Model, false, false)
	fbWhy := "" // why the first choice was passed over, when a fallback is planned instead
	if (plan == nil && why != whyNoOptIn) || (plan != nil && len(plan.Removals) > 0 && !admin) {
		first := firstNonEmpty(cfg.Model, "a "+need+" model")
		reason := why
		if plan != nil {
			first, reason = plan.Label, "making room for it would remove models, which only an admin's chat may do"
		}
		if fb := c.planFallback(need, chain, map[string]bool{}, admin, mode); fb != nil {
			plan, why, fbWhy = fb, "", fmt.Sprintf("%s could not be placed (%s)", first, reason)
		} else if plan == nil && cfg.Model != "" {
			// No fallback can go ahead by itself: the best fit, through the usual prompts, as before roles had fallbacks.
			if p, w := c.planChatLoadFor(need, "", false, false); p != nil {
				plan, why, fbWhy = p, "", fmt.Sprintf("%s could not be placed (%s)", first, reason)
			} else {
				why = w
			}
		}
	}
	if plan == nil && why == whyNoOptIn && !admin {
		return need, fmt.Sprintf("Wanted a %s model; no node lets chat switch models (an admin can turn that on on the Nodes page), so the loaded model answered.", need), nil
	}
	if plan != nil && len(plan.Removals) > 0 && !admin {
		return need, fmt.Sprintf("Wanted %s for this %s message, but making room for it would remove other models, which only an admin's chat may do; the loaded model answered.", plan.Label, need), nil
	}
	if plan == nil && why == whyNoOptIn && mode == placeAuto {
		// Every node is on Manual model control: nothing to ask, nothing to switch.
		return need, fmt.Sprintf("Wanted a %s model; every node is set to Manual model control, so the loaded model answered.", need), nil
	}
	if plan == nil && why == whyNoOptIn {
		// Nothing may switch yet: say what turning it on would do, and ask once instead of just refusing.
		if offer, _ := c.planChatLoadFor(need, cfg.Model, false, true); offer != nil {
			switch c.askAllow(ctx, chatID, need, offer) {
			case "allow_node", "allow_all":
				plan, why = c.planChatLoadFor(need, cfg.Model, false, false)
			case "cancel":
				c.setChatPrompt(chatID, nil)
				return need, "", &ChatMsg{Role: "assistant", Error: "Cancelled. Nothing was changed on the node."}
			case "ctx":
				c.setChatPrompt(chatID, nil)
				return need, "", &ChatMsg{Role: "assistant", Error: "stopped"}
			default:
				c.setChatPrompt(chatID, nil)
				return need, fmt.Sprintf("Wanted a %s model; chat may not load one yet (answered with the loaded model).", need), nil
			}
		}
	}
	if plan == nil {
		if why != "" {
			note = fmt.Sprintf("Wanted a %s model; none is loaded and %s.", need, why)
		}
		return need, note, nil
	}
	fallback := c.loadedFallback()
	plan.Why = fmt.Sprintf("for a %s chat message", need)
	if fbWhy != "" {
		plan.Why += ", fallback: " + fbWhy
	}
	// Automatic placement: a download under the limit, and the safe removals it
	// needs, go ahead without a prompt. Anything bigger still asks.
	autoGo := mode == placeAuto && plan.Bytes <= placementAutoBytes(c.currentSettings())
	if plan.Download && !autoGo {
		p := &ChatPrompt{State: "ask", Need: need, Node: plan.Node, NodeName: plan.NodeName, Model: plan.Model, Label: plan.Label,
			Bytes: plan.Bytes, Download: true, Removals: plan.Removals, Loaded: fallback}
		p.AutoGo = len(plan.Removals) == 0 && plan.Bytes < chatAutoGoBytes
		wait := chatAskOther
		if p.AutoGo {
			wait = chatAskDownload
		}
		p.Seconds = int(wait / time.Second)
		p.Deadline = time.Now().Add(wait).UnixMilli()
		switch c.askChat(ctx, chatID, p, wait) {
		case "go":
		case "cancel":
			c.setChatPrompt(chatID, nil)
			return need, "", &ChatMsg{Role: "assistant", Error: "Cancelled. Nothing was changed on the node."}
		case "ctx":
			c.setChatPrompt(chatID, nil)
			return need, "", &ChatMsg{Role: "assistant", Error: "stopped"}
		default: // loaded
			c.setChatPrompt(chatID, nil)
			return need, fmt.Sprintf("Wanted %s (%s) for %s but it needs your OK; answered with the loaded model.", plan.Label, humanBytes(plan.Bytes), need), nil
		}
	}
	text := fmt.Sprintf("Loading %s on %s…", plan.Label, plan.NodeName)
	if plan.Download {
		text = fmt.Sprintf("Downloading %s (%s) to %s and loading it…", plan.Label, humanBytes(plan.Bytes), plan.NodeName)
	}
	c.setChatPrompt(chatID, &ChatPrompt{State: "working", Need: need, Node: plan.Node, NodeName: plan.NodeName, Model: plan.Model, Label: plan.Label,
		Bytes: plan.Bytes, Download: plan.Download, Removals: plan.Removals, Loaded: fallback, Text: text})
	err := c.runChatLoad(ctx, plan)
	c.setChatPrompt(chatID, nil)
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		return need, "", &ChatMsg{Role: "assistant", Error: "stopped"}
	case err != nil:
		failed := fmt.Sprintf("Could not load %s on %s (%v)", plan.Label, plan.NodeName, err)
		return c.loadFallbackAfter(ctx, chatID, need, chain, plan, failed, admin, mode)
	case need == needVision && c.cameUpWithoutPictures(plan):
		failed := fmt.Sprintf("%s runs on %s without pictures, because its picture part did not load there", plan.Label, plan.NodeName)
		return c.loadFallbackAfter(ctx, chatID, need, chain, plan, failed, admin, mode)
	case fbWhy != "":
		return need, fmt.Sprintf("Loaded the fallback %s on %s for this %s message: %s.", plan.Label, plan.NodeName, need, fbWhy), nil
	}
	return need, fmt.Sprintf("Loaded %s on %s for this %s message.", plan.Label, plan.NodeName, need), nil
}

// roleChain is the order chat tries models in for a role: its pinned model (""
// is the best fit), then its fallbacks, then, when it is pinned, the best fit as
// the last resort, which is what chat did before roles had fallbacks.
func roleChain(cfg RoleCfg) []string {
	chain := append([]string{cfg.Model}, cfg.Fallbacks...)
	if cfg.Model != "" {
		chain = append(chain, "")
	}
	return chain
}

// planFallback plans the first model after chain[0] that can go ahead without
// a prompt: already on a node's disk, or (in Automatic placement) a download
// under the limit; removals only for an admin's chat. Models in tried are
// skipped, and the entry a plan comes from is added to tried (the best fit, "",
// is planned once only, so a run of failed loads cannot walk the whole library).
// Nothing is changed by planning.
func (c *Controller) planFallback(need string, chain []string, tried map[string]bool, admin bool, mode string) *chatLoadPlan {
	limit := placementAutoBytes(c.currentSettings())
	for _, m := range chain[1:] {
		if tried[m] {
			continue
		}
		p, _ := c.planChatLoadFor(need, m, true, false)
		if p == nil || tried[p.Model] || (len(p.Removals) > 0 && !admin) || (p.Download && (mode != placeAuto || p.Bytes > limit)) {
			continue
		}
		tried[m] = true
		return p
	}
	return nil
}

// loadFallbackAfter tries the role's fallbacks in order after a load failed,
// and says in the answer's note what happened. Each model is tried once.
func (c *Controller) loadFallbackAfter(ctx context.Context, chatID, need string, chain []string, failed *chatLoadPlan, why string, admin bool, mode string) (string, string, *ChatMsg) {
	tried := map[string]bool{failed.Model: true}
	for {
		fb := c.planFallback(need, chain, tried, admin, mode)
		if fb == nil {
			return need, why + "; answered with the loaded model.", nil
		}
		tried[fb.Model] = true
		fb.Why = fmt.Sprintf("for a %s chat message, fallback: %s failed to load on %s", need, failed.Label, failed.NodeName)
		c.setChatPrompt(chatID, &ChatPrompt{State: "working", Need: need, Node: fb.Node, NodeName: fb.NodeName, Model: fb.Model, Label: fb.Label,
			Bytes: fb.Bytes, Download: fb.Download, Removals: fb.Removals, Loaded: c.loadedFallback(),
			Text: fmt.Sprintf("%s could not load; loading its fallback %s on %s…", failed.Label, fb.Label, fb.NodeName)})
		err := c.runChatLoad(ctx, fb)
		c.setChatPrompt(chatID, nil)
		if errors.Is(ctx.Err(), context.Canceled) {
			return need, "", &ChatMsg{Role: "assistant", Error: "stopped"}
		}
		if err != nil && ctx.Err() != nil {
			return need, why + "; ran out of time before its fallbacks could load, so the loaded model answered.", nil
		}
		if err == nil {
			return need, fmt.Sprintf("%s, so its fallback %s was loaded on %s for this %s message.", why, fb.Label, fb.NodeName, need), nil
		}
		why += fmt.Sprintf(", nor its fallback %s on %s (%v)", fb.Label, fb.NodeName, err)
	}
}

// openCard is the card a chat waits on: its ID and where the answer goes.
type openCard struct {
	id  string
	ans chan string
}

// askChat shows the prompt and waits for go, loaded or cancel, or the timer.
func (c *Controller) askChat(ctx context.Context, chatID string, p *ChatPrompt, wait time.Duration) string {
	ans := make(chan string, 1)
	if p.ID == "" {
		p.ID = newID("card") // comes back with the answer, so a late tap on an older card answers nothing
	}
	c.chatSw.mu.Lock()
	if c.chatSw.prompts == nil {
		c.chatSw.prompts = map[string]openCard{}
	}
	c.chatSw.prompts[chatID] = openCard{p.ID, ans}
	c.chatSw.mu.Unlock()
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("askChat", p)()
		}

		c.chatSw.mu.Lock()
		delete(c.chatSw.prompts, chatID)
		c.chatSw.mu.Unlock()
	}()
	c.setChatPrompt(chatID, p)
	scriptAsksPerson(ctx)
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case a := <-ans:
		return a
	case <-t.C:
		if p.AutoGo {
			return "go"
		}
		return "loaded"
	case <-ctx.Done():
		return "ctx"
	}
}

// askAllow offers to turn on "Let chat switch models" for one node or all nodes and applies the answer
// (allow_node, allow_all); anything else is returned for chatSwitch to act on. Nobody answering counts as "loaded".
func (c *Controller) askAllow(ctx context.Context, chatID, need string, offer *chatLoadPlan) string {
	p := &ChatPrompt{State: "allow", Need: need, Node: offer.Node, NodeName: offer.NodeName, Model: offer.Model, Label: offer.Label,
		Bytes: offer.Bytes, Download: offer.Download, Loaded: c.loadedFallback(), Seconds: int(chatAskOther / time.Second)}
	p.Deadline = time.Now().Add(chatAskOther).UnixMilli()
	a := c.askChat(ctx, chatID, p, chatAskOther)
	switch a {
	case "allow_node":
		c.setChatSwitch(offer.Node)
	case "allow_all":
		c.setChatSwitch("")
	}
	if a == "allow_node" || a == "allow_all" {
		c.setChatPrompt(chatID, nil)
	}
	return a
}

// setChatSwitch turns Let chat switch models on for one node, or for every online node when id is "".
func (c *Controller) setChatSwitch(id string) {
	c.mu.Lock()
	var send []*nodeConn
	var settings []NodeSettings
	for nid, n := range c.nodes {
		if (id != "" && nid != id) || (id == "" && c.peekLiveLocked(nid).conn == nil) {
			continue
		}
		t := true
		n.ChatSwitch = &t
		if nc := c.peekLiveLocked(nid).conn; nc != nil {
			send = append(send, nc)
			settings = append(settings, c.nodeSettingsLocked(n))
		}
	}
	c.saveNodesLocked()
	c.mu.Unlock()
	for i, nc := range send {
		_ = nc.send("node.settings", settings[i])
	}
	c.nodesSavedNow()
}

// placing is an automatic load under way on a node, from the plan to its end.
type placing struct {
	model string
	done  chan struct{} // closed when it ended
}

// claimedLocked: an automatic load is under way, or about to start, on this node. c.mu must be held.
func (c *Controller) claimedLocked(id string) bool {
	if c.peekLiveLocked(id).placing != nil {
		return true
	}
	for _, l := range c.apiLoads {
		if l.node == id {
			return true
		}
	}
	return false
}

// runChatLoad removes the planned models, then downloads if needed and loads.
func (c *Controller) runChatLoad(ctx context.Context, plan *chatLoadPlan) error {
	// Claim the node now: its pipeline only starts after any removals and a wait for running calls.
	c.mu.Lock()
	if c.peekLiveLocked(plan.Node).placing != nil {
		c.mu.Unlock()
		return errNodeSettingUp
	}
	if !plan.byPerson && c.manualOnlyLocked(plan.Model) { // also when it was set after the load was planned
		c.mu.Unlock()
		return gaveWay{errManualOnly}
	}
	pl := &placing{model: plan.Model, done: make(chan struct{})}
	c.liveLocked(plan.Node).placing = pl
	// From here on a person's Load or Unload on the node ends this load: the removals and the wait for running calls
	// below can take minutes, and what the person chose meanwhile is not replaced.
	if plan.byPerson {
		c.handLocked(plan.Node) // loads planned before it give up, as for the Load button
	}
	note := planNote{hand: c.peekLiveLocked(plan.Node).hand, auto: !plan.byPerson}
	if plan.since > 0 {
		note.hand = plan.since - 1 // planned earlier: a card may have been open in between
	}
	ctx = context.WithValue(ctx, sinceHandKey{}, note)
	c.mu.Unlock()
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("runChatLoad", p)()
		}

		c.mu.Lock()
		c.peekLiveLocked(plan.Node).placing = nil
		c.mu.Unlock()
		close(pl.done)
	}()
	if c.loadStub != nil {
		if err := c.loadStub(ctx, plan); err != nil {
			return err
		}
		c.recordLoad(plan)
		return nil
	}
	// Nothing is removed before the new model is known to be there to get.
	if plan.Ctx <= 0 { // a second copy comes with its context, of a model the nodes already run
		ectx, ecancel := context.WithTimeout(ctx, c.chatLoadLimit(plan.Model))
		defer ecancel()
		if err := c.ensureInLibrary(ectx, plan.Model); err != nil {
			return err
		}
	}
	if len(plan.Removals) > 0 {
		if err := c.sourceStillHas(ctx, plan); err != nil {
			return fmt.Errorf("nothing was removed: %w", err)
		}
	}
	if err := c.removeForRoom(ctx, plan); err != nil {
		return err
	}
	lctx, cancel := context.WithTimeout(ctx, c.chatLoadLimit(plan.Model))
	defer cancel()
	ml := ModelLoad{Name: plan.Model, Ctx: plan.Ctx}
	if plan.borrow {
		ml.Loan = &TaskLoan{Task: loanRequest}
	}
	if err := c.loadWithPrefs(lctx, plan.Node, ml, prepareFreeWait); err != nil {
		return err
	}
	c.chatSw.noteSwitch(plan.Node)
	c.chatSw.touch(plan.Node, plan.Model)
	c.recordLoad(plan)
	return nil
}

// gaveWay is a load that did not go ahead for a reason that says nothing about the model on that node: it changed
// meanwhile, or a server did not answer just now. To noTurn it is like a person's change (errChangedByHand).
type gaveWay struct{ error }

func (g gaveWay) Is(target error) bool { return target == errChangedByHand }
func (g gaveWay) Unwrap() error        { return g.error }

// sourceStillHas asks, before anything is removed for it, whether the new model can be had: a library record can be
// years old. A model the controller holds, or one the node can copy from another node, needs no asking.
func (c *Controller) sourceStillHas(ctx context.Context, plan *chatLoadPlan) error {
	peers := len(c.pickPeers(plan.Node, plan.Model)) > 0 // the nodes a copy would really come from
	c.mu.Lock()
	m := c.models[plan.Model]
	if m == nil {
		c.mu.Unlock()
		return nil
	}
	if peers {
		// copyFromPeers copies only files it can check
		peers = len(m.Files) > 0 && !slices.ContainsFunc(m.Files, func(f ModelFile) bool { return len(f.SHA256) != 64 })
	}
	off, share, direct, repo, files := m.Offline, m.Share, m.Storage == "direct", m.Repo, slices.Clone(m.HFFiles)
	format := m.Format
	c.mu.Unlock()
	switch {
	case off:
		return gaveWay{fmt.Errorf("%s is kept in the network folder %s, which is not responding", plan.Model, c.shareName(share))}
	case !direct || format != "" || peers:
		return nil
	case repo == "":
		return gaveWay{fmt.Errorf("%s has no download address, and no node it can be copied from is connected", plan.Model)}
	}
	base := c.modelBase()
	token := c.hfTokenFor(base)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, f := range files {
		req, err := http.NewRequestWithContext(ctx, "HEAD", hfURLAt(base, repo, f), nil)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return gaveWay{fmt.Errorf("%s cannot be downloaded now: %s: %w", plan.Model, srcName(base), hideAddr(err))}
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("%s cannot be downloaded now: %s: %s for %s", plan.Model, srcName(base), httpSays(resp.StatusCode), f)
			if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
				return gaveWay{err}
			}
			return err
		}
	}
	return nil
}

// mayStillRemoveLocked says why a planned removal must not happen any more: the removals before it, and a card a person
// had open, can take minutes. c.mu must be held.
func (c *Controller) mayStillRemoveLocked(ctx context.Context, node, model string) error {
	if note, ok := ctx.Value(sinceHandKey{}).(planNote); ok && c.peekLiveLocked(node).hand != note.hand {
		return errChangedByHand
	}
	m, n := c.models[model], c.nodes[node]
	switch {
	case c.peekLiveLocked(node).hb != nil && c.peekLiveLocked(node).hb.LoadedModel == model:
		return gaveWay{fmt.Errorf("%s is loaded there by now, so it was not removed", model)}
	case m != nil && m.Pinned, n != nil && n.keptModels()[model]:
		return gaveWay{fmt.Errorf("%s is to be kept by now, so it was not removed", model)}
	}
	return nil
}

// removeForRoom removes the models a plan names from its node's disk, one at a time.
func (c *Controller) removeForRoom(ctx context.Context, plan *chatLoadPlan) error {
	// All of them first: one that may not go leaves too little room, and the others would have gone for nothing.
	c.mu.Lock()
	for _, r := range plan.Removals {
		if err := c.mayStillRemoveLocked(ctx, plan.Node, r.Name); err != nil {
			c.mu.Unlock()
			return err
		}
	}
	c.mu.Unlock()
	for _, r := range plan.Removals {
		c.mu.Lock()
		nc, not := c.peekLiveLocked(plan.Node).conn, c.mayStillRemoveLocked(ctx, plan.Node, r.Name)
		c.mu.Unlock()
		if not != nil {
			return not
		}
		if nc == nil {
			return errors.New(msgNodeOffline)
		}
		c.setNodeOp(plan.Node, OpStatus{Op: "model.remove", Target: r.Name, State: "removing"}) // before the send: the node's answer comes after it
		if err := nc.send("model.remove", ModelRemove{Name: r.Name}); err != nil {
			c.setNodeOp(plan.Node, OpStatus{Op: "model.remove", Target: r.Name, State: "failed", Error: explainErr(err)})
			return err
		}
		if err := c.waitNodeOp(ctx, plan.Node, "model.remove", r.Name, chatRemoveTimeout); err != nil {
			return fmt.Errorf("could not remove %s: %w", r.Name, err)
		}
		c.chatSw.noteRemoval(plan.Node)
		c.recordPlace(PlaceEvent{Node: plan.Node, Action: "remove", Model: r.Name, Label: r.Label, Why: "room for " + plan.Label})
	}
	return nil
}

// handleChatPrompt answers the open card: {"action": "go" | "loaded" | "cancel" | …, "id": the card's}.
func (c *Controller) handleChatPrompt(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		ID     string `json:"id"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	action := req.Action
	switch action {
	case "go", "loaded", "cancel":
	case "allow_node", "allow_all":
		if !c.me(r).isAdmin() { // a node setting: never from a plain account, whatever card is open
			writeJSON(w, 403, map[string]string{"error": "only an admin can let chat switch models on a node"})
			return
		}
	case "yes", "no", "always":
		// An action card (cluster_tools.go) asks a person. A script with an API token must not click it away,
		// as with a plan held for a click; saying no is always fine.
		if action != "no" && c.viaTokenOnly(r) {
			writeJSON(w, 403, map[string]string{"error": "this question is for a person: answer it in the web UI (an API token can only answer no)"})
			return
		}
		// Only an action card takes these.
		ch := c.getChat(r.PathValue("id"))
		var cur *ChatPrompt
		if ch != nil {
			ch.mu.Lock()
			cur = ch.Prompt
			ch.mu.Unlock()
		}
		if cur == nil || cur.State != "action" || cur.ID == "" || cur.ID != req.ID {
			writeJSON(w, 409, map[string]string{"error": "that question is no longer waiting (it may have timed out)"})
			return
		}
		// A merge uses the owner's own repository token: an admin reading the chat may only say no.
		if action != "no" && (cur.Kind == toolMergePull || cur.Kind == toolStartWorkflow) && !owns(c.me(r).ID, ch.Owner) {
			writeJSON(w, 403, map[string]string{"error": "only the project's owner can confirm this"})
			return
		}
	default:
		writeJSON(w, 400, map[string]string{"error": "action must be go, loaded, cancel, allow_node, allow_all, yes, no or always"})
		return
	}
	id := r.PathValue("id")
	c.chatSw.mu.Lock()
	card, waiting := c.chatSw.prompts[id]
	c.chatSw.mu.Unlock()
	if !waiting {
		writeJSON(w, 409, map[string]string{"error": "nothing is waiting for an answer: it may have timed out, so ask again"})
		return
	}
	// The answer must be for this card. Only turning a load down (loaded, cancel) may leave the card unnamed.
	if req.ID != card.id && !(req.ID == "" && (action == "loaded" || action == "cancel")) {
		writeJSON(w, 409, map[string]string{"error": "that question is no longer waiting (it may have timed out)"})
		return
	}
	select {
	case card.ans <- action:
	default: // two tabs, or two devices: the first answer is the one that counts
		writeJSON(w, 409, map[string]string{"error": "this question was already answered"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// canOfferSwitch reports whether turning on chat switching somewhere would give a model for need.
func (c *Controller) canOfferSwitch(need string) bool {
	p, _ := c.planChatLoadWith(need, true)
	return p != nil
}

// anySwitchNode reports whether some online node lets chat switch models.
func (c *Controller) anySwitchNode() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, n := range c.nodes {
		if n.chatSwitchOn() && c.peekLiveLocked(id).conn != nil {
			return true
		}
	}
	return false
}
