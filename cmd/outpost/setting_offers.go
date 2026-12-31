package main

// Setting offers: when a chat or the project conversation cannot do what the
// owner asked only because a setting is off, the answer carries a small card
// ("Web search is off. [Turn on web search] [Not now]") instead of just
// explaining where the setting lives. Nothing changes until the owner clicks;
// a click flips that one setting and answers the same message again.
//
// Two ways an answer gets an offer:
//   - The model is told which offerable features are off here and ends its
//     answer with a line like [[offer: web_search]] when it is blocked by one
//     (offerPrompt). The line is taken out of the text (takeOffer).
//   - Small models often just say "I can't browse the internet", so a few plain
//     phrases also count (offerPhrases), but only for a feature that is off.
//
// The registry (settingOffers) is the one place to add another case. Each
// entry says whether it changes Settings for everyone (admin) or only this
// chat; only entries that can actually be changed by one click are listed
// (a missing API key, a node's "allow commands" switch or memory pooling need
// a choice the card cannot make for the owner).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// SettingOffer is the card under an answer.
type SettingOffer struct {
	Key   string `json:"key"`             // registry key
	Why   string `json:"why"`             // one sentence: what was blocked
	Label string `json:"label"`           // the button
	Hint  string `json:"hint,omitempty"`  // what the change does, cost included
	Where string `json:"where,omitempty"` // where the setting lives, to change it back
	Admin bool   `json:"admin,omitempty"` // changes Settings for the whole cluster (an admin's call once there are other users)
	Self  bool   `json:"self,omitempty"`  // changes one of the person's own settings, not this chat's
	// Link is where the setting lives: "set-<section>" or "set-<section>#<element id>" on the Settings page, or a
	// "#/…" page. A card with LinkOnly has no apply button: a click cannot make the choice, the link goes there.
	Link     string `json:"link,omitempty"`
	LinkOnly bool   `json:"link_only,omitempty"`
}

// offerScope is where an answer was written: a chat or a project conversation.
type offerScope struct {
	chat    *Chat
	project *Project
	// declinedFrom: the project's conversation chat, whose "Not now" answers count here (chat_project.go).
	declinedFrom *Chat
	pick         *cloudPick // the paid model picked for this answer: it also plans the tasks the answer starts
	// model answered (when known): a small one gets no chat tools, so cards for tool features are not offered.
	model string
	hold  string // why the plans of the tasks this answer starts wait for the owner
	// known says whether the person gave an address, or a search of this answer found it: for the tasks the
	// answer starts (createOpts.Known). Nil: no address of such a request is read at planning.
	known func(key string) bool
	// own says whether the person gave the address themselves: a schedule, which runs unattended, opens no other.
	own func(key string) bool
}

type offerDef struct {
	key   string
	about string // for the model: what the feature does
	why   string
	label string
	where string
	how   string // the exact way there, as the model is told it when the person asks (where when empty)
	admin bool
	self  bool // a per-person setting: only the conversation's owner may click it
	tools bool // the feature is a set of chat tools: no use offering it for a small model, which gets none
	link  string
	// linkOnly: one click cannot make the choice (which connector, which skill, security); the card links there.
	linkOnly bool
	chatOK   bool // offered in chats
	projOK   bool // offered in project conversations
	// off reports whether the feature is off here and one click could turn it on.
	off func(c *Controller, s offerScope) bool
	// hint describes what turning it on does (may depend on other settings).
	hint func(c *Controller) string
	// apply turns it on.
	apply func(c *Controller, s offerScope) error
	// phrases are what a model that ignores the marker tends to say instead.
	phrases *regexp.Regexp
}

// exactDataRefusal matches a model giving up on exact data (hex, a checksum, a binary file) that a
// program could produce: "I can't generate an EDID hex string from scratch", "I cannot compute the
// SHA-256 myself". Images, audio and the like are not exact data, so they are not matched.
const exactDataRefusal = `\bI(?:'m| am)?\s+(?:currently\s+)?(?:can(?:no|')t|unable to|not able to|am not capable of|don't have the ability to)\s+(?:reliably\s+|accurately\s+|actually\s+)?(?:generate|compute|calculate|produce|create|build|construct|write out)\b[^.\n]{0,60}\b(?:hex(?:adecimal)?|checksums?|hash(?:es)?|sha-?\d*|md5|crc\d*|base64|binary|byte[- ]level|bytes?|EDID)`

var settingOffers = []offerDef{
	{
		key:    "web_search",
		about:  "searching the web for current events, prices, versions, or names you do not know",
		why:    "Web search is off, so this could not be looked up.",
		label:  "Turn on web search",
		where:  "Settings → Chat → Let chats search the web",
		link:   "set-chat#set-chatweb",
		admin:  true,
		chatOK: true, projOK: true,
		off: func(c *Controller, _ offerScope) bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return !c.settings.ChatWebSearch
		},
		hint: func(c *Controller) string {
			switch webSearchWithOnApply(c) {
			case "":
				return "Chats and project conversations may search the web. Searches use Claude (about $0.01 each, counted in Usage)."
			case "openrouter":
				return "Chats and project conversations may search the web. Searches use OpenRouter (a few cents at most, counted in Usage)."
			}
			return "Chats and project conversations may search the web with the built-in free search."
		},
		apply: func(c *Controller, _ offerScope) error {
			with := webSearchWithOnApply(c)
			return c.saveSettings(func(s *Settings) error { s.ChatWebSearch, s.ChatSearchWith = true, with; return nil }, nil)
		},
		phrases: regexp.MustCompile(`(?i)\bI(?:'m| am)?\s+(?:currently\s+)?(?:can(?:no|')t|unable to|not able to|don't have|do not have)\b[^.\n]{0,40}\b(?:brows(?:e|ing)|internet access|access (?:to )?the (?:internet|web)|web access|real[- ]time (?:data|information|access)|search(?:ing)? the (?:web|internet)|look (?:it|that|this|them) up online)`),
	},
	{
		key:    "run_code",
		about:  "running code (Python, Go or a shell script) on a node in a sandbox to check or compute something, and to produce exact data (hex or binary files, checksums, hashes, encodings, conversions)",
		why:    "Run code is off in this chat, so nothing could be run.",
		label:  "Turn on Run code",
		where:  "Run code in the ＋ menu",
		how:    "the ＋ button at the left of the message box, then Run code (for this chat only; Settings → Defaults turns it on for new ones). A node also needs Allow commands, which an admin turns on on the Nodes page. There is no setting for it on the project itself",
		chatOK: true,
		off: func(c *Controller, s offerScope) bool {
			if s.chat == nil {
				return false
			}
			s.chat.mu.Lock()
			on := s.chat.RunCode
			s.chat.mu.Unlock()
			// Offered with no node that allows commands too: the page then says so and shows the way to the
			// Nodes page (chatRunHint in web/chat.js), instead of the person hearing nothing.
			return !on
		},
		hint: func(c *Controller) string {
			if len(c.execNodes()) == 0 {
				return "This chat may run code on a node that allows commands. No online node allows them now; you are shown where to switch that on."
			}
			return "This chat may run code on a node that allows commands, in the same sandbox as task tests."
		},
		apply: func(_ *Controller, s offerScope) error {
			s.chat.mu.Lock()
			s.chat.RunCode = true
			s.chat.saveLocked()
			s.chat.mu.Unlock()
			return nil
		},
		phrases: regexp.MustCompile(`(?i)\bI(?:'m| am)?\s+(?:can(?:no|')t|unable to|not able to|don't have the ability to|do not have the ability to)\s+(?:actually\s+)?(?:run|execute)\s+(?:code|it|this|that|the (?:code|script|program)|programs?|scripts?)\b|\brun[_ ]code\b[` + "`" + `"]?\s+(?:is\s+)?(?:currently\s+)?(?:switched|turned)\s+off|\b(?:enable|switch on|turn on)\s+(?:the\s+)?[` + "`" + `"]?run[_ ]code\b|` + exactDataRefusal),
	},
	{
		key:    "memory",
		about:  "remembering facts about the owner across conversations",
		why:    "Memory is off, so this will not be remembered.",
		label:  "Turn on memory",
		where:  "Settings → Memory",
		link:   "set-mem#set-mem-on",
		admin:  true,
		chatOK: true, projOK: true,
		off: func(c *Controller, _ offerScope) bool { return !c.memoryOn() },
		hint: func(*Controller) string {
			return "Remembered facts go into chats and project conversations, and answers may suggest new ones."
		},
		apply: func(c *Controller, _ offerScope) error {
			return c.saveSettings(func(s *Settings) error { s.MemoryOff = false; return nil }, nil)
		},
	},
	{
		key:    "cluster_tools",
		tools:  true,
		about:  "checking the cluster (nodes, loaded models, tasks, speed estimates) and, for admins, loading or unloading a model, with tools",
		why:    "Cluster tools are off, so the nodes, models and tasks could not be checked.",
		label:  "Turn on cluster tools",
		where:  "Settings → Chat → Let chats use cluster tools",
		link:   "set-chat#set-clustertools",
		admin:  true,
		chatOK: true, projOK: true,
		off: func(c *Controller, _ offerScope) bool { return !c.clusterToolsOn() },
		hint: func(*Controller) string {
			return "Models on your nodes may check the nodes, models and tasks; anything that changes the cluster still asks first."
		},
		apply: func(c *Controller, _ offerScope) error {
			return c.saveSettings(func(s *Settings) error { s.ChatClusterToolsOff = false; return nil }, nil)
		},
	},
	{
		key:    "skills",
		tools:  true,
		about:  "using, making and saving skills (instructions for particular jobs, such as making pictures or 3D models)",
		why:    "Skills are off, so no skill could be used or saved.",
		label:  "Turn on skills",
		where:  "Settings → Chat → Let chats use skills",
		link:   "set-chat#set-chatskills",
		admin:  true,
		chatOK: true, projOK: true,
		off: func(c *Controller, _ offerScope) bool { return !c.skillsOn() },
		hint: func(*Controller) string {
			return "Models on your nodes may use everyone's turned-on skills and offer to save new ones; saving always asks first."
		},
		apply: func(c *Controller, _ offerScope) error {
			return c.saveSettings(func(s *Settings) error { s.ChatSkillsOff = false; return nil }, nil)
		},
	},
	{
		// Per person (recall.go): the card turns it on for the chat's owner only, and only the owner may click it
		// (handleSettingOffer), so an admin writing in someone else's chat can never switch on that person's lookups.
		key:    offerPastChats,
		self:   true,
		tools:  true,
		about:  "looking up the owner's own earlier chats and saved memory, when they refer to an earlier conversation, decision or piece of work",
		why:    "Looking up your past chats is off, so earlier conversations could not be checked.",
		label:  "Turn on past-chat lookups",
		where:  "Settings → Memory → Let chats look up my past chats and memory",
		link:   "set-mem#pref-recall",
		chatOK: true, projOK: true,
		off: func(c *Controller, s offerScope) bool {
			ch := s.chat
			if ch == nil {
				ch = s.declinedFrom // the project chat path: the person's own conversation chat
			}
			if ch == nil {
				return false
			}
			return !c.chatRecallOn(ownerID(ch.Owner))
		},
		hint: func(*Controller) string {
			return "For you only: models on your nodes may search and open your own earlier chats and read your memory when you mention earlier work. Each lookup shows under the answer; nothing is sent to Claude or OpenRouter."
		},
		apply: func(c *Controller, s offerScope) error {
			c.setChatRecall(c.chatOwnerOf(s.chat.ID), true)
			return nil
		},
		phrases: regexp.MustCompile(`(?i)\bI(?:'m| am)?\s+(?:can(?:no|')t|don't|do not|unable to|not able to)\s+(?:have\s+)?(?:access|see|recall|remember|look (?:at|up|back)|view|read|retrieve|search)\b[^.\n]{0,40}\b(?:(?:our|your|my)\s+(?:previous|past|earlier|prior|old|other|last)\s+(?:chats?|conversations?|discussions?)|(?:previous|past|earlier|prior)\s+(?:chats|conversations)\s+with (?:me|you)|(?:chat|conversation) history)|\bno (?:memory|record|access to(?: any)?)\s+(?:of\s+)?(?:our|your)\s+(?:(?:previous|past|earlier|prior)\s+(?:chats?|conversations?)|(?:chat|conversation) history)|\beach (?:new )?(?:conversation|chat)(?: with me)? starts (?:fresh|from scratch|anew)`),
	},
	{
		key:      "connectors",
		about:    "reaching an outside service (a notes app, a home automation hub, another MCP server) through a connector; none is set up yet",
		why:      "No connector is set up, so no outside service could be reached.",
		label:    "Open Connectors in Settings",
		where:    "Settings → Connections → Connectors",
		link:     "set-conn#cn-card",
		linkOnly: true,
		admin:    true,
		chatOK:   true, projOK: true,
		off: func(c *Controller, _ offerScope) bool { return len(c.connectorsFor(adminID, true)) == 0 },
		hint: func(*Controller) string {
			return "A connector needs the server's address and maybe a key, so it is added by hand; then turn it on in a chat from the ＋ menu."
		},
	},
	{
		key:      "local_only",
		about:    "reaching anything outside the local network (web search, web pages, Claude, OpenRouter, model downloads), which local-only mode blocks",
		why:      "Local-only mode is on, so nothing outside your network could be reached.",
		label:    "Open Security in Settings",
		where:    "Settings → Security and tokens → Keep the cluster off the internet",
		link:     "set-sec#set-localonly",
		linkOnly: true,
		admin:    true,
		chatOK:   true, projOK: true,
		off: func(c *Controller, _ offerScope) bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.settings.LocalOnly
		},
		hint: func(*Controller) string {
			return "Local-only mode is a security choice, so it is not switched off from a chat."
		},
	},
	{
		key:      "skill_off",
		about:    "using a skill the owner turned off for themselves",
		why:      "A skill that fits is turned off for you.",
		label:    "Open Skills",
		where:    "the Skills page",
		link:     "#/skills",
		linkOnly: true,
		self:     true,
		tools:    true,
		chatOK:   true, projOK: true,
		off: func(c *Controller, s offerScope) bool { return c.skillsOn() && len(c.skillsOff(s.owner(c))) > 0 },
		hint: func(*Controller) string {
			return "Which skill to turn back on is your choice, so the card opens the Skills page."
		},
	},
}

const offerPastChats = "past_chats"

// webSearchWithOnApply is who searches once web search is turned on from a card:
// what Settings already says if that can work, else the free built-in search
// (no Claude key) so the click is never a step into "skipped: no API key".
func webSearchWithOnApply(c *Controller) string {
	c.mu.Lock()
	with, orModel := c.settings.ChatSearchWith, c.settings.OpenRouterModel
	c.mu.Unlock()
	switch with {
	case "local":
		return with
	case "openrouter":
		if c.openRouterKey() != "" && orModel != "" {
			return with
		}
	default:
		if c.anthropicKey() != "" {
			return ""
		}
	}
	return "local"
}

func offerDefFor(key string) *offerDef {
	for i := range settingOffers {
		if settingOffers[i].key == key {
			return &settingOffers[i]
		}
	}
	return nil
}

func (d *offerDef) fits(s offerScope) bool {
	return (s.chat != nil && d.chatOK) || (s.project != nil && d.projOK)
}

// offerOpen reports whether d may be offered here now: it fits, it is off, the
// owner did not say Not now to it in this conversation, and the owner could click
// it (a cluster setting is offered only in an admin's conversation).
func (c *Controller) offerOpen(d *offerDef, s offerScope, declined []string) bool {
	if d.admin && !c.isAdminUID(s.owner(c)) {
		return false
	}
	if d.tools && s.model != "" && smallModel(s.model) {
		return false // turning it on would not help: small models get no chat tools (chat.go)
	}
	return d.fits(s) && !slices.Contains(declined, d.key) && d.off(c, s)
}

// owner is the person whose conversation this is.
func (s offerScope) owner(c *Controller) string {
	switch {
	case s.chat != nil:
		return ownerID(s.chat.Owner) // set when the chat is made and never changed
	case s.declinedFrom != nil:
		return ownerID(s.declinedFrom.Owner)
	case s.project != nil:
		s.project.mu.Lock()
		defer s.project.mu.Unlock()
		return ownerID(s.project.Owner)
	}
	return ""
}

// isAdminUID: the person is an enabled admin (the single password, with no accounts, is the admin).
func (c *Controller) isAdminUID(uid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.users) == 0 {
		return uid == "" || ownerID(uid) == adminID
	}
	u := c.activeUserLocked(ownerID(uid))
	return u != nil && u.isAdmin()
}

// declinedOffers is what the owner said Not now to in this conversation.
func declinedOffers(s offerScope) []string {
	switch {
	case s.chat != nil:
		s.chat.mu.Lock()
		defer s.chat.mu.Unlock()
		return append([]string(nil), s.chat.OffersDeclined...)
	case s.declinedFrom != nil:
		s.declinedFrom.mu.Lock()
		defer s.declinedFrom.mu.Unlock()
		return append([]string(nil), s.declinedFrom.OffersDeclined...)
	case s.project != nil:
		pc := s.project.chatLog()
		pc.mu.Lock()
		defer pc.mu.Unlock()
		return append([]string(nil), pc.OffersDeclined...)
	}
	return nil
}

// offerPrompt is the system prompt paragraph naming the features that are off
// here, or "" when none is.
func (c *Controller) offerPrompt(s offerScope) string {
	declined := declinedOffers(s)
	var lines []string
	first := ""
	for i := range settingOffers {
		d := &settingOffers[i]
		if c.offerOpen(d, s, declined) {
			line := "- " + d.key + ": " + d.about
			if how := firstNonEmpty(d.how, d.where); how != "" {
				line += ". Switched on at: " + how
			}
			lines = append(lines, line)
			if first == "" {
				first = d.key
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n\nThese features are switched off here, and the owner can switch one on (most with a single click). Asked where, give only the place written here:\n" + strings.Join(lines, "\n") +
		"\nIf you cannot do what the owner asked only because one of them is off, say so in one short sentence, give the best answer you can without it, and end your answer with a line like [[offer: " + first + "]] naming that feature. Use it only when the feature is really needed, at most once per answer."
}

// offersKey carries the offerPrompt text of an answer, so that it can be taken out again once the model is known.
type offersKey struct{}

// withoutOffers is the system prompt without the offerPrompt paragraph, for a small model. Such a model copies the
// example marker instead of answering: with the paragraph a 0.5B model wrote the marker and nothing else 20 times out
// of 150, to questions like "List five fruits", and never without it (2026-12-23, after the lab2 soak kept finding
// empty answers). Its plain words ("I cannot search the web") still bring up a card (takeOffer).
func withoutOffers(ctx context.Context, system string) string {
	if o, _ := ctx.Value(offersKey{}).(string); o != "" {
		return strings.Replace(system, o, "", 1)
	}
	return system
}

var offerMarkRe = regexp.MustCompile(`(?i)\[\[\s*offer\s*:\s*([a-z_]+)\s*\]\]`)

// takeOffer removes offer markers from an answer and returns the card to show,
// if any: the first marked feature that is open here, else the first open one
// whose plain phrases the answer uses.
func (c *Controller) takeOffer(text string, s offerScope) (string, *SettingOffer) {
	var marked []string
	for _, m := range offerMarkRe.FindAllStringSubmatch(text, -1) {
		marked = append(marked, strings.ToLower(m[1]))
	}
	if len(marked) > 0 {
		text = strings.TrimSpace(offerMarkRe.ReplaceAllString(text, ""))
	}
	declined := declinedOffers(s)
	plain := strings.NewReplacer("**", "", "__", "", "’", "'").Replace(text) // "I **cannot** look at…", "don’t": emphasis and curly apostrophes must not hide a phrase
	pick := func(d *offerDef) *SettingOffer {
		return &SettingOffer{Key: d.key, Why: d.why, Label: d.label, Hint: d.hint(c), Where: d.where, Admin: d.admin, Self: d.self, Link: d.link, LinkOnly: d.linkOnly}
	}
	for _, k := range marked {
		if d := offerDefFor(k); d != nil && c.offerOpen(d, s, declined) {
			return text, pick(d)
		}
	}
	for i := range settingOffers {
		d := &settingOffers[i]
		if d.phrases != nil && d.phrases.MatchString(plain) && c.offerOpen(d, s, declined) {
			return text, pick(d)
		}
	}
	return text, nil
}

// takeChatOffer is takeOffer for a plain chat's answer. A very small model can
// answer with nothing but the marker it was shown as an example; with no card
// to show for it, that is an empty answer and must not be saved as a good one.
func takeChatOffer(c *Controller, msg *ChatMsg, s offerScope) {
	had := strings.TrimSpace(msg.Text) != ""
	msg.Text, msg.Offer = c.takeOffer(msg.Text, s)
	if had && strings.TrimSpace(msg.Text) == "" {
		guardEmptyChat(msg)
	}
}

// mayChangeSetting: a cluster setting is an admin's to change; the rest (this chat's Run code, the person's own
// lookups) are the conversation's owner's, checked in handleSettingOffer.
func (c *Controller) mayChangeSetting(r *http.Request, d *offerDef) bool {
	return !d.admin || c.me(r).isAdmin()
}

// handleSettingOffer answers a card: {"chat"|"project", "msg", "key", "act": "apply"|"dismiss"}.
// apply turns the setting on, takes the card off the message and, when that
// message is the latest answer, answers the owner's message again.
func (c *Controller) handleSettingOffer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Chat    string `json:"chat"`
		Project string `json:"project"`
		Msg     string `json:"msg"`
		Key     string `json:"key"`
		Act     string `json:"act"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil || (req.Act != "apply" && req.Act != "dismiss") {
		writeJSON(w, 400, map[string]string{"error": "act must be apply or dismiss"})
		return
	}
	d := offerDefFor(req.Key)
	if d == nil {
		writeJSON(w, 400, map[string]string{"error": "unknown setting: reload the page, or check the API call against the docs"})
		return
	}
	var s offerScope
	switch {
	case req.Chat != "":
		// Plain users reach this route (userAny): only for their own chats; an admin may answer a card anywhere.
		if s.chat = c.getChat(req.Chat); s.chat == nil || !(owns(c.me(r).ID, s.chat.Owner) || c.me(r).isAdmin()) {
			writeJSON(w, 404, map[string]string{"error": gone("chat")})
			return
		}
		if c.projectLost(c.me(r).ID, c.itemProject("chat", s.chat.ID)) {
			writeJSON(w, 403, map[string]string{"error": msgProjectLost})
			return
		}
	case req.Project != "":
		if s.project = c.getProject(req.Project); s.project == nil || c.projectAccess(c.me(r).ID, s.project) == "" {
			writeJSON(w, 404, map[string]string{"error": gone("project")})
			return
		}
		s.chat = c.projectConvChatFor(s.project, c.me(r).ID, true) // the card is on a message of the project's conversation chat
	default:
		writeJSON(w, 400, map[string]string{"error": "name the chat or project"})
		return
	}
	fit := s
	if req.Project != "" {
		fit = offerScope{project: s.project} // the card was offered under the project's rules: no Run code
	}
	if !d.fits(fit) {
		writeJSON(w, 400, map[string]string{"error": "that setting does not apply here"})
		return
	}
	if d.linkOnly && req.Act == "apply" {
		writeJSON(w, 400, map[string]string{"error": "this setting is changed where the card links to"})
		return
	}
	if d.self && !owns(c.me(r).ID, c.chatOwnerOf(s.chat.ID)) {
		writeJSON(w, 403, map[string]string{"error": "only the chat's owner can turn on lookups of their own past chats"})
		return
	}
	if req.Act == "apply" && !c.mayChangeSetting(r, d) {
		writeJSON(w, 403, map[string]string{"error": "only an admin can change this setting"})
		return
	}
	if req.Act == "apply" && d.off(c, s) {
		if err := d.apply(c, s); err != nil {
			writeJSON(w, 500, map[string]string{"error": "could not save the setting: " + err.Error()})
			return
		}
	}
	retried := c.chatOfferDone(s.chat, req.Msg, d.key, req.Act == "apply")
	writeJSON(w, 200, map[string]bool{"ok": true, "retried": retried})
}

// chatOfferDone takes the card off the message, remembers a Not now, and after
// an apply regenerates that answer when it is the latest and the chat is idle.
// Not an answer that started a task or wrote to a thread: it would do so again.
func (c *Controller) chatOfferDone(ch *Chat, msgID, key string, applied bool) bool {
	ch.mu.Lock()
	i := ch.msgIndex(msgID)
	if i >= 0 {
		ch.Messages[i].Offer = nil
	}
	if !applied && !slices.Contains(ch.OffersDeclined, key) {
		ch.OffersDeclined = append(ch.OffersDeclined, key)
	}
	if applied && i >= 1 && i == len(ch.Messages)-1 && ch.Busy == "" && ch.Messages[i].Role == "assistant" && len(ch.Messages[i].Tasks)+len(ch.Messages[i].Threads) == 0 {
		all := ch.cutTail(i)
		c.beginAnswerLocked(ch, all, len(all)) // unlocks ch.mu
		return true
	}
	ch.saveLocked()
	ch.mu.Unlock()
	taskLive.changed("chat_" + ch.ID)
	return false
}
