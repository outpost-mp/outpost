package main

// Chat mode (idea 14): talk straight to a model on a node, no planning and no
// files. A conversation is kept on the controller (data/chats/<id>.json);
// nodes keep nothing. Replies stream to the browser through the same live hub
// tasks use (key "chat_<id>"). A chat only takes a free node slot, so it never
// interrupts task work; it waits up to chatWait for one.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"outpost/internal/store"
)

type ChatMsg struct {
	ID   string `json:"id"`
	Role string `json:"role"` // user | assistant
	Text string `json:"text"`
	// ByHand: sent from the web UI by a signed-in person. Done: merges and starts made on this message
	// (projects_always.go).
	ByHand bool `json:"by_hand,omitempty"`
	// Typed is the same for the message that started the chat and for an answer on a card. It says what the person wrote (project_known.go), but
	// lets no merge or start skip its card, as ByHand can.
	Typed bool `json:"typed,omitempty"`
	// Retried: the project chat's message whose answer failed was given one more try (retryThread).
	Retried bool      `json:"retried,omitempty"`
	Done    []string  `json:"done,omitempty"`
	Images  []string  `json:"images,omitempty"` // user: screenshots saved with the chat (chat_images.go)
	Docs    []DocInfo `json:"docs,omitempty"`   // user: documents read into text (chat_docs.go)
	// Outside: the text of this message came from, or an answer that read, text from outside the cluster (web
	// pages, link documents, files of a cloned project). Messages a marked answer sends to threads, and thread
	// reports, carry it so the next turn also asks before starting work (chatOutside).
	Outside bool `json:"outside,omitempty"`
	// ReplyTo is the id of an earlier message of this chat that the user quoted (the Reply menu item).
	// The model gets that message's text as a "> quote" ahead of this one; edit and regenerate keep it.
	ReplyTo string `json:"reply_to,omitempty"`
	Node    string `json:"node,omitempty"` // who answered
	// Calls: ids of this answer's model calls that call captures kept (callcapture.go). Only the ids are saved
	// with the chat; the text stays in the controller's memory for a day, and Details says the calls were kept.
	Calls  []string `json:"calls,omitempty"`
	Model  string   `json:"model,omitempty"` // the model that answered
	TPS    float64  `json:"tok_s,omitempty"`
	Prompt int      `json:"prompt_tokens,omitempty"` // tokens in the prompt of the last model call
	Cached int      `json:"cached_tokens,omitempty"` // of those, how many the node reused from its cache
	Cut    bool     `json:"cut,omitempty"`           // the answer stopped at the length limit (the UI offers Continue)
	Think  string   `json:"think,omitempty"`         // a thinking model's thinking, shown folded; never sent back to the model
	ThinkS int      `json:"think_s,omitempty"`       // about how many seconds it thought
	Error  string   `json:"error,omitempty"`
	// Partial is what the answer had written when it was stopped or failed (Error says which). It is shown above the
	// error, and the model sees it as its own words in the next turn.
	Partial string `json:"partial,omitempty"`
	Note    string `json:"note,omitempty"` // e.g. that the web was searched, or why it was not
	// Sources and Searched: the stash passages the answer was given and what was searched (stash_chat.go).
	Sources  []StashSource `json:"sources,omitempty"`
	Searched string        `json:"searched,omitempty"`
	At       time.Time     `json:"at"`
	// Other versions of the conversation from this message on (chat_versions.go):
	// an edit adds one on the user message, a regenerate on the answer. Ver is
	// this version's place among all of them, counted from 0.
	Alts []ChatAlt `json:"alts,omitempty"`
	Ver  int       `json:"ver,omitempty"`
	// Suggest is a fact the answering model offered to remember (memory.go),
	// shown under the answer until the owner remembers or dismisses it.
	Suggest string `json:"suggest,omitempty"`
	// askLater asks for Suggest once the answer is saved, on a slow node (chat_slow.go). Never kept with the message.
	askLater func(context.Context) string
	// Skill: a skill the person picked for this message (＋ menu or /name, skills_chat.go); its text is added to
	// the system message when this message is answered. SkillName is kept for the label under the message.
	Skill     string `json:"skill,omitempty"`
	SkillName string `json:"skill_name,omitempty"`
	// SuggestRule: the suggestion came from a 👎 note, so it is a rule about how to answer and may go to instructions as well as memory (chat_react.go).
	SuggestRule bool `json:"suggest_rule,omitempty"`
	// React is the owner's mark on this answer, "up" or "down", and ReactNote what went wrong (chat_react.go).
	React     string `json:"react,omitempty"`
	ReactNote string `json:"react_note,omitempty"`
	// Opinion is what the advisor said about this answer, and Advised the advisor whose opinion this answer was
	// written with (chat_opinion.go).
	Opinion *ChatOpinion `json:"opinion,omitempty"`
	Advised string       `json:"advised,omitempty"`
	// Need is what the message needed when Auto chose the model: coding, vision or general (chat_switch.go).
	Need string `json:"need,omitempty"`
	// Runs are the programs the model ran for this answer (chat_run.go).
	Runs []CodeRun `json:"runs,omitempty"`
	// Research is the record of a research-mode answer: its sub-questions and findings (research.go).
	Research *ResearchRun `json:"research,omitempty"`
	// Offer is a setting that blocked this answer, shown as a card until answered (setting_offers.go).
	Offer *SettingOffer `json:"offer,omitempty"`
	// Schedules are the schedules this answer proposes, shown as cards (project_schedule.go).
	Schedules []ScheduleCard `json:"schedules,omitempty"`
	// Project conversations (chat_project.go): tasks this answer started, the files and pages it
	// looked at, a research report's question and the Stash resource it was saved as, and the
	// cost of a cloud planner's answer. Old versions ignore them.
	Tasks []string `json:"tasks,omitempty"`
	Reads []string `json:"reads,omitempty"`
	// ReadsIn is the project whose files Reads names: a chat can be moved to another one.
	ReadsIn string `json:"reads_in,omitempty"`
	Held    string `json:"held,omitempty"` // what a paid model was not given, and why; always shown under the answer
	// Cmd is the slash command this answer is the result of ("/status"); the result is the Text (chat_commands.go).
	Cmd      string  `json:"cmd,omitempty"`
	Question string  `json:"question,omitempty"`
	Saved    string  `json:"saved,omitempty"`
	Cost     float64 `json:"cost_usd,omitempty"`
	// Auto marks a message Outpost wrote on the owner's behalf (a task or research finished, projects_continue.go): the label shown instead of the text.
	Auto string `json:"auto,omitempty"`
	// Status is the grouped list on an Outpost message about threads and tasks the project chat
	// started (needs you, done, still working; project_status_post.go).
	Status *StatusPost `json:"status,omitempty"`
	Ask    *AskCard    `json:"ask,omitempty"` // for the page only: a question with choices that ends the answer (chatForPage)
	// Known: the project chat gave this answer for the owner, from what they had said (project_known.go). On its message
	// into the thread, and on the one that tells the owner.
	Known *KnownAnswer `json:"known,omitempty"`
	// Catch: the one post over what came from this message on while the person was away (project_catchup.go).
	Catch *CatchUp `json:"catch,omitempty"`
	// Acts are what the choices of a question merge or start, looked up when it was asked, and Order the ones that
	// the owner's click on such a choice allows (project_click.go).
	Acts  []AskAct `json:"acts,omitempty"`
	Order []AskAct `json:"order,omitempty"`
	// Picked: the text is a choice a model wrote, which the owner clicked.
	Picked bool `json:"picked,omitempty"`
	// Heard: this is only a line about what the owner wrote in a thread (project_note.go).
	Heard *HeardNote `json:"heard,omitempty"`
	// From marks a user message the project chat sent into a thread on the owner's behalf ("project chat"; project_threads_coord.go).
	From string `json:"from,omitempty"`
	// Fwd are the owner's own messages in such a message, and Coord what the project chat added to them; Text has both,
	// for the model (project_forward.go).
	Fwd   []FwdMsg `json:"fwd,omitempty"`
	Coord string   `json:"coord,omitempty"`
	// Also are Outpost's own lines in it, such as files that were not passed on (addNote).
	Also string `json:"also,omitempty"`
	// Card: the owner answered this thread's question on its card in the project chat, so the project chat hears what came of it (reportsUp).
	Card bool `json:"card,omitempty"`
	// OwnURLs are the addresses in such a message that the person had typed in the project chat (pageKey form, set by
	// ownURLsIn). The message is not the person's words, but these links are theirs, so an answer may open them.
	OwnURLs []string `json:"own_urls,omitempty"`
	// NotOwnURLs are the addresses that were in such a message before the person edited it and are not theirs (notOwnURLs).
	NotOwnURLs []string `json:"not_own_urls,omitempty"`
	// Edited: the person edited such a message, so most of it is still text they did not write (webStats.carried).
	Edited bool `json:"edited_sent,omitempty"`
	// Threads are the project threads this answer started (project_threads.go).
	Threads  []string `json:"threads,omitempty"`
	SentTo   []string `json:"sent_to,omitempty"` // the ones of Threads that were there already and got a message
	research string   // the research question this answer asked for, started after it is saved
	// filesFrom is the paid service that answered the message these files came with, "" for the nodes; checked again when
	// a waiting message is delivered (filesAllowed).
	filesFrom string
}

type Chat struct {
	ID    string `json:"id"`
	Owner string `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin (users.go)
	Title string `json:"title"`
	// Summary stands in for the oldest messages once they no longer fit the model's context
	// (chat_summary.go): it covers the first SumCount messages after the system message, and
	// SumKey identifies exactly those messages, so a changed history is summarized again.
	Summary  string `json:"summary,omitempty"`
	SumCount int    `json:"sum_count,omitempty"`
	SumKey   string `json:"sum_key,omitempty"`
	// Loading is the name of the node that is loading its idle-unloaded model back for the answer being written; the page says so.
	Loading string `json:"loading,omitempty"`
	// AutoTitle: the title is still the cut-down first message, so the first answer renames it (chat_title.go).
	AutoTitle bool      `json:"auto_title,omitempty"`
	Node      string    `json:"node"` // "auto" or a node id
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
	Messages  []ChatMsg `json:"messages"`
	GroupID   string    `json:"group_id,omitempty"` // sidebar group (groups.go)
	// Archived chats leave the sidebar and the project lists; "Archived chats" in the sidebar filter shows them.
	// Sending a message to one brings it back (see chatArchive in groups.go).
	Archived bool `json:"archived,omitempty"`
	// Imported is the key of a chat that came from another AI app (import_apps.go), and ImportedAt when it came.
	Imported   string    `json:"imported,omitempty"`
	ImportedAt time.Time `json:"imported_at,omitzero"`
	// Resolved: the person is done with this project thread. It moves to the end of the Threads pane until something new
	// happens in it.
	Resolved bool `json:"resolved,omitempty"`
	// SeenAt is when the owner last looked at this conversation of a project, and NoticeFor the question or failure of
	// this thread they were notified of (project_catchup.go).
	SeenAt    time.Time `json:"seen_at,omitzero"`
	NoticeFor string    `json:"notice_for,omitempty"`
	seenSaved time.Time
	// Pinned keeps a project thread at the top of the Threads pane, until it is unpinned or resolved.
	Pinned bool `json:"pinned,omitempty"`
	// Instructions are this chat's standing rules, added to the system prompt.
	Instructions string `json:"instructions,omitempty"`
	Busy         string `json:"busy,omitempty"` // "" | waiting | answering (not saved meaningfully; reset at load)
	// PendingAlts and PendingVer: the earlier versions of the answer being written
	// again (Regenerate). They are saved while the answer is on its way, so a
	// controller restart in between does not lose the old answer (loadChats
	// puts them on the restart note).
	PendingAlts []ChatAlt `json:"pending_alts,omitempty"`
	PendingVer  int       `json:"pending_ver,omitempty"`
	MemTries    int       `json:"mem_tries,omitempty"`     // answers that asked for a memory suggestion (memory.go)
	Connectors  []string  `json:"connectors,omitempty"`    // connectors (connectors.go) this chat may use
	RunCode     bool      `json:"run_code,omitempty"`      // the model may run code on an exec node (chat_run.go)
	NetOpen     bool      `json:"net_open,omitempty"`      // "Per chat" only: code the model runs here may use the network (ownnet.go); closed at first
	RunCodeAuto bool      `json:"run_code_auto,omitempty"` // Run code was on from the start (some node allows commands), not chosen by the owner: quiet when it cannot be used
	Ahead       int       `json:"ahead,omitempty"`         // while Busy is "waiting": how many calls get a node first (fairline.go)
	RunOn       string    `json:"run_on,omitempty"`        // while Busy is "running": the node running it
	Stashes     []string  `json:"stashes,omitempty"`       // stashes searched before each answer (stash_chat.go)
	// OffersDeclined are setting offers the owner said Not now to here (setting_offers.go).
	OffersDeclined []string `json:"offers_declined,omitempty"`
	// Research is the live state of a research answer while it works (research.go).
	Research *ResearchRun `json:"research,omitempty"`
	// Prompt is the question or progress line while Auto gets a model (chat_switch.go); not saved.
	Prompt *ChatPrompt `json:"prompt,omitempty"`
	// ProjectID makes this a conversation of a project (chat_project.go): the project's
	// text and file tools join the prompt. "" is a plain chat. Old versions ignore it.
	ProjectID string `json:"project_id,omitempty"`
	// ParentID makes a project conversation a thread of the project chat it names (project_threads.go).
	ParentID string `json:"parent_id,omitempty"`
	// Queued and Unreported are saved so that a restart loses neither (resumeWaiting). Queued: messages from the
	// project chat that wait for this thread's answer (queueToThread). Unreported: what this project chat has still to
	// be told of its threads and tasks (addReport).
	Queued     []queuedMsg  `json:"queued,omitempty"`
	Unreported []keptReport `json:"unreported,omitempty"`
	// Reading is the file and web chips of the answer being written in a project conversation; not kept.
	Reading []string `json:"reading,omitempty"`
	// Agent: a coding tool started this chat over MCP (mcp_handoff.go). Its prompts are written by an agent, not
	// typed by the owner, so its answers get no tools at all: no cluster actions, Always allow, SSH or APIs.
	Agent bool `json:"agent,omitempty"`

	// MoreTools: the model asked for the tools held back on a slow node, so this chat keeps them (chat_slow.go).
	MoreTools bool `json:"more_tools,omitempty"`

	aff          chatAff  // the node and model that answered last (chat_cache.go); memory only
	slow         chatSlow // whether its node reads slowly (chat_slow.go); memory only
	onceNode     string   // the picker's choice for the next answer only (planner_handover.go)
	needOverride string   // the next answer is for this need (the "chosen for" menu)
	projRes      bool     // the busy work is a project research run (chat_project.go)
	dir          string
	cancel       context.CancelFunc
	cancelAsk    context.CancelFunc            // ends the memory question asked after a saved answer (askLater, chat_slow.go)
	opinions     map[string]context.CancelFunc // second opinions being asked for, by message (chat_opinion.go)
	useOpinion   *opinionUse                   // the next answer is written with this opinion
	// opinionOutside: the answer being written has an opinion that saw text from outside. The marked answer it is about has
	// left the conversation, so chatOutside asks this as well.
	opinionOutside bool
	delivering     bool         // somebody is waiting to deliver Queued
	untaken        []keptReport // Unreported as it was read from disk, until takeUpWaiting has taken it up; memory only
	answerNode     string       // the model choice of the answer being written, also one for this message only; memory only
	deleted        bool         // set when the chat is removed: saveLocked then does nothing
	sender         string       // who last posted to this chat's routes (recall.go); memory only
	mu             sync.Mutex
}

// Timings, shortened by tests.
var (
	chatWait    = 5 * time.Minute  // for a free node
	chatTimeout = 15 * time.Minute // one answer
)

const (
	maxChatMsgChars = 32000
	maxChats        = 500   // active chats one person may have (archived chats and project threads do not count)
	maxChatsStore   = 20000 // chats of every kind the controller holds for everyone together
)

func (c *Controller) chatsDir() string { return filepath.Join(c.dataDir, "chats") }

func (ch *Chat) saveLocked() { ch.saveAsLocked(keepInFolder) }

// saveAsLocked saves the chat; with keepNoOld the second copy does not keep what was just removed from it either.
func (ch *Chat) saveAsLocked(how store.Kept) {
	if ch.deleted {
		return
	}
	if ch.dir == "" {
		return // a chat made by a test: it has no place on disk
	}
	b, _ := json.MarshalIndent(ch, "", "  ")
	if noChatCopies.Load() { // the controller is going back to a version that does not know the copies
		how = keepPlain
	}
	_ = keepFile("chat "+ch.ID, filepath.Join(ch.dir, ch.ID+".json"), b, 0o600, how)
}

func (c *Controller) loadChats() {
	c.chatMu.Lock()
	defer c.chatMu.Unlock()
	c.chats = map[string]*Chat{}
	ents, _ := os.ReadDir(c.chatsDir())
	var lost []string
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("loadChats", p)()
		}
		c.noteItemsLost("chat", lost)
	}()
	for _, e := range ents {
		if main, ok := strings.CutSuffix(e.Name(), ".json.bak"); ok {
			// Not taken back by itself: an older version deletes a chat without its second copy (lost_chats.go).
			if _, err := os.Lstat(filepath.Join(c.chatsDir(), main+".json")); errors.Is(err, os.ErrNotExist) {
				c.noteLostChat(main)
			}
			continue
		}
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		ch := &Chat{}
		if err := c.loadItem(func() string { return fmt.Sprintf("chat %q", ch.Title) }, filepath.Join(c.chatsDir(), e.Name()), func(b []byte) error {
			*ch = Chat{}
			if err := json.Unmarshal(b, ch); err != nil {
				return err
			}
			if ch.ID+".json" != e.Name() {
				return fmt.Errorf("it holds the chat %q", ch.ID)
			}
			return nil
		}); err != nil {
			lost = append(lost, "chats/"+e.Name())
			log.Printf("chat %s could not be read and is left out: %v", e.Name(), explainErr(err))
			continue
		}
		c.readyLoadedChat(ch)
		c.chats[ch.ID] = ch
	}
}

// readyLoadedChat sets right a chat that was just read from disk: nothing of what was running for it runs now.
func (c *Controller) readyLoadedChat(ch *Chat) {
	if n := len(ch.Messages); ch.Busy != "" && n > 0 && (ch.Messages[n-1].Role == "user" || len(ch.PendingAlts) > 0) {
		// Saved while an answer was on its way and never finished: say so,
		// so the message does not sit there unanswered without a word.
		// The versions of an answer that was being written again go on the note,
		// so the old answer can still be picked.
		ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "assistant", Error: chatRestartNote, At: time.Now(), Alts: ch.PendingAlts, Ver: ch.PendingVer})
	}
	ch.untaken = ch.Unreported
	ch.PendingAlts, ch.PendingVer = nil, 0
	stopCutOffResearch(ch.Messages, "stopped: the controller restarted while this research was running")
	opinionCutOff(ch.Messages)
	ch.dir, ch.Busy, ch.Ahead, ch.RunOn, ch.Research, ch.Prompt, ch.Reading, ch.Loading = c.chatsDir(), "", 0, "", nil, nil, nil, ""
}

// chatRestartNote stands in for an answer that a controller restart cut off.
const chatRestartNote = "The controller restarted while this was being answered. Send it again."

// stopCutOffResearch marks research answers that were still working when the controller ended as
// stopped: nothing runs them after a restart, and a card saved as "writing" would show as live for
// ever, with a Stop button that stops nothing. The same goes for the copy in a branch. why is the error shown. Not
// saved here: the next save of the chat keeps it.
func stopCutOffResearch(msgs []ChatMsg, why string) {
	for i := range msgs {
		if r := msgs[i].Research; r == nil || r.Stage == "done" || r.Stage == "failed" || r.Stage == "stopped" {
			continue
		}
		r := *msgs[i].Research // a copy: a branch's message shares it with the chat where the research goes on
		r.Lanes = slices.Clone(r.Lanes)
		r.Stage = "stopped"
		msgs[i].Research = &r
		for j := range r.Lanes {
			if l := &r.Lanes[j]; l.Status == "waiting" || l.Status == "working" {
				l.Status = "stopped"
			}
		}
		if msgs[i].Error == "" {
			msgs[i].Error = why
		}
	}
}

func (c *Controller) getChat(id string) *Chat {
	c.chatMu.Lock()
	defer c.chatMu.Unlock()
	return c.chats[id]
}

// allChats is every chat of the moment, for a caller that has to look into them: c.chatMu is not kept while waiting for
// one chat, which holds its own lock while it is saved, on a slow disk for seconds. Every other chat would wait as well.
func (c *Controller) allChats() []*Chat {
	c.chatMu.Lock()
	defer c.chatMu.Unlock()
	chats := make([]*Chat, 0, len(c.chats))
	for _, ch := range c.chats {
		chats = append(chats, ch)
	}
	return chats
}

func (c *Controller) chatRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/chats", c.auth(c.handleListChats))
	mux.HandleFunc("POST /api/chats", c.auth(c.once(c.handleNewChat)))
	mux.HandleFunc("POST /api/chats/archive-older", c.auth(c.handleArchiveOlder))
	mux.HandleFunc("GET /api/chats/{id}", c.auth(c.handleGetChat))
	mux.HandleFunc("DELETE /api/chats/{id}", c.auth(c.handleDeleteChat))
	mux.HandleFunc("POST /api/chats/{id}/messages", c.auth(c.once(c.handleChatSend)))
	mux.HandleFunc("POST /api/chats/{id}/stop", c.auth(c.handleChatStop))
	mux.HandleFunc("GET /api/chats/{id}/image", c.auth(c.handleChatImage))
	mux.HandleFunc("GET /api/chats/{id}/doc", c.auth(c.handleChatDoc))
	mux.HandleFunc("POST /api/chats/doc-url", c.auth(c.handleChatDocURL))
	mux.HandleFunc("POST /api/speech/transcribe", c.auth(c.handleSpeechTranscribe))
	mux.HandleFunc("POST /api/chats/{id}/schedule", c.authSession(c.handleScheduleCard))
	mux.HandleFunc("POST /api/chats/{id}/runcode", c.auth(c.handleChatRunCode))
	mux.HandleFunc("POST /api/chats/{id}/netopen", c.auth(c.handleChatNetOpen))
	mux.HandleFunc("POST /api/setting-offer", c.auth(c.handleSettingOffer))
	mux.HandleFunc("POST /api/chats/{id}/stash", c.auth(c.handleChatStash))
	mux.HandleFunc("GET /api/chats/{id}/run-file", c.auth(c.handleChatRunFile))
	mux.HandleFunc("GET /api/chats/{id}/events", c.authSession(c.handleChatEvents))
	mux.HandleFunc("POST /api/chats/{id}/edit", c.auth(c.once(c.handleChatEdit)))
	mux.HandleFunc("POST /api/chats/warm", c.auth(c.handleChatWarm))
	mux.HandleFunc("POST /api/chats/{id}/prompt", c.auth(c.handleChatPrompt))
	mux.HandleFunc("POST /api/chats/{id}/command", c.auth(c.handleChatCommand))
	c.connectorRoutes(mux)
	c.sshRoutes(mux)
	c.apiRoutes(mux)
	mux.HandleFunc("POST /api/chats/{id}/seen", c.auth(c.handleChatSeen))
	mux.HandleFunc("POST /api/chats/{id}/react", c.auth(c.handleChatReact))
	mux.HandleFunc("POST /api/chats/{id}/regenerate", c.auth(c.once(c.handleChatRegenerate)))
	mux.HandleFunc("POST /api/chats/{id}/opinion", c.auth(c.once(c.handleChatOpinion)))
	mux.HandleFunc("POST /api/chats/{id}/version", c.auth(c.handleChatVersion))
	mux.HandleFunc("POST /api/chats/{id}/branch", c.auth(c.handleChatBranch))
	mux.HandleFunc("POST /api/chats/{id}/instructions", c.auth(c.handleChatInstructions))
}

// handleListChats lists chats. ?project=<id> lists that project's conversations, ?project=all every
// chat; without it (or with none) only chats that are in no project, as before projects had chats.
func (c *Controller) handleListChats(w http.ResponseWriter, r *http.Request) {
	f := r.URL.Query().Get("project")
	me := c.me(r)
	uid := me.ID
	if f != "" && f != "all" && f != "none" && c.canUseProject(me, f) {
		c.ensureMainChat(f)
	}
	list := c.chatSummariesArch(uid, f, r.URL.Query().Get("archived") == "1")
	if p := c.getProject(f); p != nil && f != "all" && f != "none" {
		c.markWaitingThreads(p, uid, list)
	}
	writeJSONGzip(w, r, 200, list)
}

// markWaitingThreads adds to the threads of a project what the Threads pane and the thread cards show: "state" (needs,
// working, failed, done), "line" (what it is doing, what it asks, or what came out of it), and "waiting": true when it
// waits on the owner (the last answer ends with a question, or a task the thread started needs them).
func (c *Controller) markWaitingThreads(p *Project, uid string, list []map[string]any) {
	works, now := c.threadWorks(p, uid), time.Now()
	for _, m := range list {
		id, _ := m["id"].(string)
		if m["parent_id"] == nil {
			continue
		}
		c.chatMu.Lock()
		ch := c.chats[id]
		c.chatMu.Unlock()
		if ch == nil {
			continue
		}
		ch.mu.Lock()
		state, line := threadLineLocked(ch, works[id], now)
		m["state"], m["line"] = state, line
		if state == "needs" {
			m["waiting"] = true
		}
		ch.mu.Unlock()
	}
}

// chatSummaries is the chat list for the sidebar, newest first (also pushed
// with the state, state_stream.go): the chats that are in no project.
func (c *Controller) chatSummaries(uid string) []map[string]any { return c.chatSummariesFor(uid, "") }

func (c *Controller) chatSummariesFor(uid, filter string) []map[string]any {
	return c.chatSummariesArch(uid, filter, false)
}

// chatSummariesArch lists the active chats, or with archived the archived ones only.
func (c *Controller) chatSummariesArch(uid, filter string, archived bool) []map[string]any {
	out := []map[string]any{}
	for _, ch := range c.allChats() {
		ch.mu.Lock()
		if !ch.deleted && owns(uid, ch.Owner) && ch.Archived == archived && c.chatInFilter(ch, filter) {
			m := map[string]any{"id": ch.ID, "title": ch.Title, "updated": ch.Updated, "busy": ch.Busy, "messages": len(ch.Messages), "group_id": ch.GroupID}
			if ch.Archived {
				m["archived"] = true
			}
			if ch.ProjectID != "" {
				m["project_id"] = ch.ProjectID
				if ch.ParentID != "" {
					m["parent_id"] = ch.ParentID
				}
				if ch.Resolved {
					m["resolved"] = true
				}
				if ch.Pinned {
					m["pinned"] = true
				}
				if p := c.getProject(ch.ProjectID); p != nil && p.mainChatFor(uid) == ch.ID {
					m["main"] = true
				}
			}
			out = append(out, m)
		}
		ch.mu.Unlock()
	}
	slices.SortFunc(out, func(a, b map[string]any) int {
		return cmp.Or(b["updated"].(time.Time).Compare(a["updated"].(time.Time)), cmp.Compare(a["id"].(string), b["id"].(string)))
	})
	return out
}

func (c *Controller) handleGetChat(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	b := c.chatForPage(ch)
	writeBytesGzip(w, r, 200, b) // a long chat is megabytes, and read again after every answer
}

type chatReq struct {
	Text    string        `json:"text"`
	Node    string        `json:"node"` // "auto" or a node id; empty keeps the chat's choice
	Once    bool          `json:"once"` // Node is for this message only; the chat keeps its own choice
	Images  []imageUpload `json:"images"`
	Docs    []imageUpload `json:"docs"`     // PDF, DOCX, XLSX, ODT, CSV (chat_docs.go)
	ReplyTo string        `json:"reply_to"` // a message of this chat to quote (follow-ups only)
	// Instructions (new chats only): nil takes the default from Settings.
	Instructions *string  `json:"instructions"`
	NetOpen      bool     `json:"net_open"`   // new chats only: the owner opened the network for code the model runs (Per chat setting; ownnet.go)
	RunCode      *bool    `json:"run_code"`   // new chats only: nil takes the owner's default (off until they switched Run code on); true or false decides
	Need         string   `json:"need"`       // coding | vision | general: answer for this need (Auto only)
	Stashes      []string `json:"stashes"`    // new chats only: stashes to search
	Connectors   []string `json:"connectors"` // new chats only: connectors to use (connectors.go)
	ProjectID    string   `json:"project_id"` // new chats only: a conversation of this project (chat_project.go)
	ParentID     string   `json:"parent_id"`  // new chats only: a thread of this project chat (project_threads.go)
	Command      bool     `json:"command"`    // new chats only: Text is a slash command; run it and keep the result, no model answers (chat_commands.go)
	Pick         bool     `json:"pick"`       // Text is a choice a model wrote, clicked on a question card (project_ask.go)
	Asks         string   `json:"asks"`       // with Pick: the message whose question it answers
	Card         bool     `json:"card"`       // Text answers a thread on its card in the project chat (ChatMsg.Card)
	Skill        string   `json:"skill"`      // a skill picked for this message (skills_chat.go)
}

func (req *chatReq) check() error {
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" && len(req.Images) == 0 && len(req.Docs) == 0 {
		return errors.New("type a message first")
	}
	if utf8.RuneCountInString(req.Text) > maxChatMsgChars {
		return fmt.Errorf("messages are limited to %d characters", maxChatMsgChars)
	}
	return nil
}

// checked validates the message and its images (type, size, count) and, when
// there are images, that whoever answers can read them (pictureCheck).
func (req *chatReq) checked(c *Controller, uid string) ([]llmImage, error) {
	if err := req.check(); err != nil {
		return nil, err
	}
	if len(req.Docs) > 0 && req.Text == "" && len(req.Images) == 0 {
		req.Text = "Read the attached document and summarize it."
	}
	if len(req.Images) == 0 {
		return nil, nil
	}
	imgs, err := decodeImages(req.Images)
	if err != nil {
		return nil, err
	}
	if err := c.pictureCheck(firstNonEmpty(req.Node, "auto"), req.ProjectID, uid); err != nil {
		return nil, err
	}
	return imgs, nil
}

func (c *Controller) handleNewChat(w http.ResponseWriter, r *http.Request) {
	var req chatReq
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.Command && !strings.HasPrefix(strings.TrimSpace(req.Text), "/") {
		// An attachment lets the text be empty; appendCommand needs the command word.
		writeJSON(w, 400, map[string]string{"error": "a command starts with /"})
		return
	}
	req.ProjectID = normProjectID(req.ProjectID)
	if req.ProjectID != "" && !c.canUseProject(c.me(r), req.ProjectID) {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	imgs, err := req.checked(c, c.me(r).ID)
	var docs []chatDoc
	if err == nil {
		docs, err = readChatDocs(req.Docs)
	}
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if len(imgs)+len(docs) > 0 {
		if err := c.canSave("the attached file"); err != nil {
			writeJSON(w, 507, map[string]string{"error": err.Error()})
			return
		}
	}
	if projectOnlyNode(req.Node) && req.ProjectID == "" {
		writeJSON(w, 400, map[string]string{"error": msgProjectOnlyNode})
		return
	}
	sk, ok := c.pickedSkill(c.me(r).ID, req.Skill)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "no such skill, or it is turned off"})
		return
	}
	if req.ParentID != "" {
		if par := c.getChat(req.ParentID); par == nil || req.ProjectID == "" || par.projectID() != req.ProjectID || !owns(c.me(r).ID, par.Owner) {
			writeJSON(w, 400, map[string]string{"error": "a thread needs a project chat of the same project"})
			return
		}
	}
	now, typed := time.Now(), c.byHand(r)
	ch := &Chat{ID: newID("chat"), Owner: c.me(r).ID, ParentID: req.ParentID, Title: chatTitle(firstNonEmpty(req.Text, "Image")), AutoTitle: req.ProjectID == "" && req.ParentID == "", Node: firstNonEmpty(req.Node, "auto"), ProjectID: req.ProjectID, Stashes: c.validStashIDsFor(c.me(r).ID, req.Stashes), Connectors: c.validConnectorIDs(c.me(r), req.Connectors), Created: now, Updated: now, dir: c.chatsDir()}
	if req.Once && req.Node != "" && req.ProjectID != "" {
		ch.Node, ch.onceNode = chatPlanner, req.Node
	}
	switch {
	case req.RunCode != nil:
		ch.RunCode = *req.RunCode
	case req.ParentID == "" && !req.Command:
		// Off unless the owner switched Run code on before: their last choice is the default for new chats
		// and project conversations (runCodeDefault). Nothing turns it on for them.
		ch.RunCode = c.runCodeDefault(ch.Owner)
	}
	ch.NetOpen = req.NetOpen && c.ownNetMode() == ownNetChat
	ch.Agent = agentChatFrom(r.Context())
	if validNeed(req.Need) && !req.Command {
		ch.needOverride = req.Need
	}
	if req.Instructions != nil { // the person's own instructions are not copied in: chatSystemPromptIn adds them to every chat
		ch.Instructions = clipChatInstructions(*req.Instructions)
	}
	c.chatMu.Lock()
	if err := c.chatRoomLocked(ch.Owner, ch.ParentID != ""); err != nil {
		c.chatMu.Unlock()
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	c.chats[ch.ID] = ch
	c.chatMu.Unlock()
	if req.ProjectID != "" && req.ParentID == "" {
		c.claimProjectChat(req.ProjectID, ch.ID)
	}
	if req.Command {
		c.appendCommand(r, ch, req.Text)
	} else if err := c.startChatReplyPicked(ch, req.Text, imgs, docs, "", sk, "", false, func(m *ChatMsg) { m.Typed = typed }); err != nil {
		c.removeChat(ch.ID) // it has no message
		writeJSON(w, 507, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"id": ch.ID})
}

func (c *Controller) handleChatSend(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	var req chatReq
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	ch.mu.Lock()
	if req.Node == "" {
		req.Node = ch.Node
	}
	plainPlanner := projectOnlyNode(req.Node) && ch.ProjectID == ""
	req.ProjectID = ch.ProjectID // whose planner reads a picture (pictureCheck)
	uid := ch.Owner
	ch.mu.Unlock()
	if plainPlanner {
		writeJSON(w, 400, map[string]string{"error": msgProjectOnlyNode})
		return
	}
	imgs, err := req.checked(c, uid)
	var docs []chatDoc
	if err == nil {
		docs, err = readChatDocs(req.Docs)
	}
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if len(imgs)+len(docs) > 0 {
		if err := c.canSave("the attached file"); err != nil {
			writeJSON(w, 507, map[string]string{"error": err.Error()})
			return
		}
	}
	sk, ok := c.pickedSkill(c.me(r).ID, req.Skill)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "no such skill, or it is turned off"})
		return
	}
	ch.mu.Lock()
	if validNeed(req.Need) && ch.Busy == "" {
		ch.needOverride = req.Need
	}
	ch.mu.Unlock()
	byHand := c.byHand(r)
	if err := c.startChatReplyPicked(ch, req.Text, imgs, docs, req.ReplyTo, sk, req.Node, req.Once, c.markPicked(r, req.Pick), func(m *ChatMsg) {
		m.Card = req.Card
		m.Typed = req.Card && byHand // also for a click on a choice, which is not ByHand
		m.Picked = req.Pick
		if req.Pick && byHand {
			m.Order = ch.orderedLocked(req.Asks, req.Text)
		}
	}); err != nil {
		code := 507
		if errors.Is(err, errChatBusy) {
			code = 409
		} else {
			ch.mu.Lock()
			ch.needOverride = "" // it was for this message
			ch.mu.Unlock()
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleChatStop(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	ch.mu.Lock()
	if ch.cancel != nil {
		ch.cancel()
	}
	ch.mu.Unlock()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleDeleteChat(w http.ResponseWriter, r *http.Request) {
	if !c.removeChat(r.PathValue("id")) {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleChatEvents(w http.ResponseWriter, r *http.Request) {
	if c.getChat(r.PathValue("id")) == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, 500, map[string]string{"error": "this connection cannot stream the answer: ask without streaming, or check the proxy in front of Outpost"})
		return
	}
	id := r.PathValue("id")
	serveLive(w, r, fl, "chat_"+id, func() bool { return c.streamStillOK(r, "chat", id) })
}

func chatTitle(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	if short := clipRunes(t, 60); short != t {
		t = short + "…"
	}
	return t
}

// startChatReply adds the user's message and answers it in the background. It
// returns false, and changes nothing, while the chat is still answering: the
// check and the Busy mark happen under one lock, so a double send cannot start
// two answers.
func (c *Controller) startChatReply(ch *Chat, text string) bool {
	return c.startChatReplyImgs(ch, text, nil)
}

func (c *Controller) startChatReplyImgs(ch *Chat, text string, imgs []llmImage) bool {
	return c.startChatReplyAll(ch, text, imgs, nil, "")
}

func (c *Controller) startChatReplyAll(ch *Chat, text string, imgs []llmImage, docs []chatDoc, replyTo string) bool {
	return c.startChatReplySkill(ch, text, imgs, docs, replyTo, nil)
}

// startChatReplySkill is startChatReplyAll with a skill the person picked for this message (nil for none).
func (c *Controller) startChatReplySkill(ch *Chat, text string, imgs []llmImage, docs []chatDoc, replyTo string, sk *Skill) bool {
	return c.startChatReplyPicked(ch, text, imgs, docs, replyTo, sk, "", false) == nil
}

var errChatBusy = errors.New("an answer is still being written: wait for it, or press Stop first")

// startChatReplyPicked also takes the picker's choice, under the same lock: an automatic answer that starts just before
// must not be given a paid model picked for this message. node "" leaves the choice as it is.
// It returns errChatBusy, or why the pictures could not be saved; then nothing was sent.
func (c *Controller) startChatReplyPicked(ch *Chat, text string, imgs []llmImage, docs []chatDoc, replyTo string, sk *Skill, node string, once bool, mark ...func(*ChatMsg)) error {
	ch.mu.Lock()
	if ch.Busy != "" {
		ch.mu.Unlock()
		return errChatBusy
	}
	names, err := ch.saveImages(imgs)
	if err != nil { // a question about a picture that is not there gets an answer about nothing
		ch.mu.Unlock()
		log.Printf("chat %s: saving images failed: %v", ch.ID, explainErr(err))
		return errors.New("the picture could not be saved, so the message was not sent: " + explainErr(err))
	}
	if node != "" {
		ch.pickNodeLocked(node, once)
	}
	if replyTo != "" && ch.msgIndex(replyTo) < 0 {
		replyTo = "" // not a message of this chat
	}
	id := newID("m")
	msg := ChatMsg{ID: id, Role: "user", Text: text, Images: names, Docs: ch.saveDocs(id, docs), ReplyTo: replyTo, At: time.Now()}
	if sk != nil {
		msg.Skill, msg.SkillName = sk.ID, sk.Name
	}
	for _, f := range mark {
		f(&msg)
	}
	ch.Messages = append(ch.Messages, msg)
	c.beginAnswerLocked(ch, nil, 0)
	return nil
}

// beginAnswerLocked answers the conversation as it stands (its last message is
// the user's) in the background. It is called with ch.mu held and Busy empty,
// and unlocks ch.mu. A deleted chat is not answered. alts and ver, when set, become the new answer's other
// versions (a regenerate).
func (c *Controller) beginAnswerLocked(ch *Chat, alts []ChatAlt, ver int) {
	opinion := ch.useOpinion
	ch.useOpinion, ch.opinionOutside = nil, opinion != nil && opinion.outside
	if ch.deleted { // a message still on its way to a chat that is gone (queueToThread): it must not keep a node busy
		ch.mu.Unlock()
		return
	}
	if c.accountOff(ch.Owner) { // a message queued before the account was switched off: nothing answers in its name
		ch.mu.Unlock()
		return
	}
	ch.stopAskLocked()
	pref := firstNonEmpty(ch.onceNode, ch.Node)
	ch.onceNode = ""
	timeout := lineLongest(chatWait) + chatTimeout
	if pref == chatResearch {
		timeout = researchTimeout
	}
	ctx, cancel := context.WithTimeout(forItem(asUser(context.Background(), ch.Owner), ch.ID), timeout)
	ctx = withLinePlace(ctx, func(ahead int) {
		ch.mu.Lock()
		ch.Ahead = ahead
		ch.mu.Unlock()
		taskLive.changed("chat_" + ch.ID)
	})
	ch.Updated, ch.Busy, ch.Ahead, ch.cancel, ch.Archived, ch.Resolved = time.Now(), "waiting", 0, cancel, false, false // an answer brings an archived chat or a resolved thread back
	hist := chatHistoryDocs(ch.Messages, ch.imageURI, ch.docText)
	var proj *Project // set for a conversation of a project that still exists (chat_project.go)
	if ch.ProjectID != "" {
		proj = c.getProject(ch.ProjectID)
		if proj != nil && c.projectLost(ch.Owner, ch.ProjectID) {
			proj = nil // the owner of this conversation lost the project: no instructions, files or searchable files of it
		}
	}
	if projectOnlyNode(pref) && proj == nil {
		pref = "auto" // the project's planner is for project conversations only
	}
	ch.answerNode = pref // a thread this answer starts is answered by the same choice (startProjectThreads)
	hist[0].Content = c.chatSystemFor(ch, proj)
	stashIDs := append([]string(nil), ch.Stashes...)
	askMem := ch.MemTries < maxMemoryTries && c.memorySuggestOn()
	if askMem {
		for _, m := range ch.Messages {
			askMem = askMem && m.Suggest == ""
		}
	}
	ch.PendingAlts, ch.PendingVer = alts, ver
	ch.saveLocked()
	skillID, owner := lastUserSkill(ch.Messages), ch.Owner
	ownersTurn := ch.sentByOwnerLocked()                              // now: a later click in the chat must not change whose turn this is
	bg := &bgReq{uid: ownerID(ch.Owner), project: ch.ProjectID != ""} // skills_background.go: what the background skills look at
	users := 0
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		if m := ch.Messages[i]; m.Role == "user" {
			if users == 0 {
				bg.text, bg.docs = m.Text, len(m.Docs) > 0
			}
			users++
		}
	}
	bg.first = users == 1
	ch.mu.Unlock()
	scope := offerScope{chat: ch}
	cloud := false      // the project's cloud planner answers (chat_project.go)
	var pick *cloudPick // the paid model picked for this answer (planner_handover.go)
	if isCloudNode(pref) {
		pk := parseCloudPick(pref)
		pref, cloud, pick = "", true, &pk
	} else if proj != nil && pref == chatPlanner {
		pref, cloud = c.resolveProjectPlanner(proj, ch.Owner)
	}
	if pref != chatResearch {
		offers := c.offerPrompt(scope)
		hist[0].Content += offers
		ctx = context.WithValue(ctx, offersKey{}, offers) // a small model does not get to see them (withoutOffers)
	}
	if text, name := c.explicitSkillText(ownerID(owner), skillID); text != "" { // taken after ch.mu is released: it reads the skill store
		hist[0].Content += text
		// A short reminder next to the question as well: in a long system message a model can lose the skill's rule
		// (live lab run, 2026-12-12). Only the request carries it; the saved message is unchanged.
		if last := len(hist) - 1; last > 0 && hist[last].Role == "user" {
			hist[last].Content += "\n\n(The skill " + name + " is picked for this message: follow its instructions in the system message.)"
		}
	}
	if last := len(hist) - 1; opinion != nil && last > 0 && hist[last].Role == "user" {
		hist[last].advice, hist[last].carried = opinion.prompt(), true
		hist[last].addFront(hist[last].advice) // in front: a long document at the end may be cut
	}
	taskLive.changed("chat_" + ch.ID)
	run := c.newCodeRunner(ch, func(node string) {
		ch.mu.Lock()
		ch.Busy, ch.RunOn = "answering", ""
		if node != "" {
			ch.Busy, ch.Ahead, ch.RunOn = "running", 0, node
		}
		ch.mu.Unlock()
		taskLive.changed("chat_" + ch.ID)
	})
	bg.runOn = run != nil
	ctx = context.WithValue(ctx, bgKey{}, bg)
	outFlag := &outsideFlag{}
	ctx = context.WithValue(ctx, outsideKey{}, outFlag) // set by whatever reads outside text in this answer
	if opinion != nil {
		ctx = context.WithValue(ctx, opinionKey{}, opinion) // for a cloud planner, which does not get hist (answerProjectCloud)
		if opinion.outside {
			outFlag.set()
		}
	}
	ctx = context.WithValue(ctx, ownersTurnKey{}, ownersTurn)
	if skillID != "" && !cloud && c.skillsOn() { // a cloud planner is not given the text (chat_project.go)
		if s := c.skillFor(ownerID(owner), skillID); s != nil && s.current().Outside {
			outFlag.set() // its text is in the system message, also where the answer has no chat tools to mark it
		}
	}
	go func() {
		defer cancel()
		ctx = withPriorOutside(ctx, ch)                                           // for answers without the cluster tools, which take it from the chat themselves
		direct := proj != nil && !cloud && pref != chatResearch && len(alts) == 0 // may skip the chat model (project_route_direct.go)
		alone := false                                                            // and needs no pick for it
		var status ChatMsg                                                        // a question about the threads that Outpost answers itself, also for a cloud planner (project_status_ask.go)
		known := false
		if proj != nil && pref != chatResearch && len(alts) == 0 {
			if status, known = c.clickAtOnce(ctx, proj, ch); !known {
				status, known = c.statusAtOnce(ctx, proj, ch)
			}
			direct, alone = direct && !known, known
		}
		if direct {
			if ask, clear := directAsk(ch); clear {
				alone = !c.mayContinueThread(proj, owner, ask)
			} else {
				_, _, alone = c.toldThread(proj, ch)
			}
		}
		if proj != nil && pref != chatResearch && len(alts) == 0 && !alone {
			// decide.go: runs beside the answer; projectBlocks takes the pick. Not for Regenerate: the message
			// was already routed once, and a second pass would send it to the thread again.
			c.startRouteDecision(proj, ch)
		} else {
			routeRuns.Delete(ch.ID)
		}
		started := func() {
			ch.mu.Lock()
			ch.Busy, ch.Ahead = "answering", 0
			ch.mu.Unlock()
			taskLive.changed("chat_" + ch.ID)
		}
		var msg ChatMsg
		var found *stashFound
		var pj *projectCtx
		capCtx, kept := withCaptureIDs(ctx, ch.ID) // the calls an admin's call captures keep for this answer (callcapture.go)
		routed := false                            // the message went to a thread without the chat model
		if known {
			msg, routed = status, true
			if status.Outside { // the list quotes a thread that read text from outside
				outFlag.set()
			}
		} else if direct {
			msg, routed = c.routeAtOnce(ctx, proj, ch)
		} else if proj != nil && pref == chatResearch && len(alts) == 0 {
			msg, routed = c.researchAtOnce(proj, ch)
		}
		switch {
		case routed:
		case cloud:
			started()
			msg = c.answerProjectCloud(capCtx, ch, proj, pick)
		case pref == chatResearch:
			msg = c.answerResearch(capCtx, ch, hist, started)
		default:
			sctx, f := c.withStash(capCtx, c.projectStashIDs(stashIDs, proj), hist)
			found = f
			if proj != nil {
				pj = c.newProjectCtx(ch, proj)
				sctx = context.WithValue(sctx, projectCtxKey{}, pj)
			}
			msg = c.answerChatRun(sctx, ch.ID, pref, hist, askMem, run, started)
		}
		found.apply(&msg)
		msg.Calls = kept.list()
		if proj != nil && len(msg.Reads) > 0 {
			msg.ReadsIn = proj.ID
		}
		if opinion != nil {
			msg.Advised = opinion.model
		}
		// The mark is saved on the answer in every chat (not only projects), so the next turns still ask first (AT-2).
		// Only this answer's own reads and the message it answers count, never older marks: otherwise one mark would
		// copy itself onto every later answer and never lapse.
		msg.Outside = outFlag.get() || pj.tainted() || lastUserOutside(ch)
		if pref != chatResearch && msg.Error == "" {
			switch {
			case cloud, routed:
			case proj != nil:
				sc := scope
				if pj != nil {
					sc.known, sc.own = pj.ws.knownURL, pj.ws.userURL
				}
				asked, own := false, ""
				if next := c.askAgain(ch.ID, msg.Text); next != nil {
					sc.hold = next.hold
					if again, said := c.askNodeAgain(capCtx, ch.ID, pref, hist, msg.Text, next.prompt); again != "" {
						msg.Text, asked, msg.Calls = again, true, kept.list()
					} else {
						msg.Text, own = next.own(msg.Text, said)
					}
				}
				if errors.Is(ctx.Err(), context.Canceled) {
					msg.Error = "stopped" // stopped while asked again: nothing is started
					break
				}
				c.applyProjectBlocks(ch, proj, &msg, sc, outFlag.get() || pj.tainted() || chatOutside(ch))
				if asked {
					msg.Note = joinNotes(msg.Note, askedAgainNote)
				}
				if len(msg.Threads) > 0 {
					msg.Note = joinNotes(msg.Note, own)
				}
			default:
				sc := scope
				sc.model = msg.Model // a small model gets no tools: no card for a tool feature
				takeChatOffer(c, &msg, sc)
			}
		}
		if proj != nil && msg.Error == "" {
			msg.Acts = c.askActs(ctx, proj, owner, ch.ID, msg.Text)
		}
		ask := msg.askLater
		msg.askLater = nil
		var askCtx context.Context
		ch.mu.Lock()
		msg.ID, msg.At, msg.Alts, msg.Ver = newID("m"), time.Now(), alts, ver
		foldReport(ch.Messages, &msg)
		ch.Messages = append(ch.Messages, msg)
		ch.PendingAlts, ch.PendingVer = nil, 0 // they are on the answer now
		ch.Updated, ch.Busy, ch.Ahead, ch.RunOn, ch.cancel, ch.Reading = time.Now(), "", 0, "", nil, nil
		wantTitle := msg.Error == "" && !cloud && pref != chatResearch && proj == nil
		if msg.research != "" && proj != nil {
			c.beginProjectResearchLocked(ch, proj, msg.research) // keeps the chat busy until the report is in
		}
		report := ch.ParentID != "" && reportsUp(ch.Messages)
		if ask != nil && !ch.deleted {
			askCtx, ch.cancelAsk = context.WithCancel(ctx) // in one step with Busy, so that the next message always finds it
		}
		ch.saveLocked()
		ch.mu.Unlock()
		taskLive.changed("chat_" + ch.ID)
		if askCtx != nil && !c.askAfterAnswer(askCtx, ch, msg.ID, ask) {
			wantTitle = false // the next message is waiting for the node, or the chat is gone; the next answer asks for the title
		}
		if wantTitle { // after the memory question, which carries on from the prompt the node has just read
			c.maybeAutoTitle(ch, hist, msg.Text)
		}
		if report {
			c.threadAnswered(ch, msg)
		} else if parent := ch.parentID(); parent != "" {
			c.threadHeard(ch, msg)
			if stops(msg) { // an answer to the owner in their own thread
				c.noticeLater(parent)
			}
		}
	}()
}

// quoteReply returns the "> quote" lines for a message that replies to the one with id, or "".
func quoteReply(msgs []ChatMsg, id string) string {
	if id == "" {
		return ""
	}
	for _, q := range msgs {
		if q.ID != id {
			continue
		}
		t := strings.TrimSpace(strings.TrimSuffix(q.Text, cutOffMark))
		if t == "" {
			return ""
		}
		if r := []rune(t); len(r) > 600 {
			t = string(r[:600]) + "…"
		}
		who := "the assistant's earlier message"
		if q.Role == "user" {
			who = "the user's earlier message"
		}
		return "(Replying to " + who + ":)\n> " + strings.ReplaceAll(t, "\n", "\n> ") + "\n\n"
	}
	return ""
}

// chatHistoryDocs turns the stored messages into the model's conversation.
// Of a failed answer only what it had written stays. It attaches saved images (read through load) to
// the newest messages that have some, at most chatHistoryImages in all (older
// images are left out of the call but stay in the chat), and puts each
// message's documents (read through doc) after its text.
func chatHistoryDocs(msgs []ChatMsg, load func(string) string, doc func(DocInfo) string) []ChatMessage {
	out := []ChatMessage{{Role: "system", Content: chatBase()}}
	left := chatHistoryImages
	imgOf := make([][]string, len(msgs))
	for i := len(msgs) - 1; i >= 0 && load != nil; i-- {
		if msgs[i].Error != "" {
			continue
		}
		for j := len(msgs[i].Images) - 1; j >= 0 && left > 0; j-- {
			if u := load(msgs[i].Images[j]); u != "" {
				imgOf[i] = append([]string{u}, imgOf[i]...)
				left--
			}
		}
	}
	for i, m := range msgs {
		if m.Error != "" {
			m.Text, m.Images = m.Partial, nil // "" leaves it out
		}
		if m.Text == "" && len(m.Images) == 0 {
			continue
		}
		text := strings.TrimSuffix(m.Text, cutOffMark)
		if text == "" {
			text = "Describe this image."
		}
		typed := text
		quote := quoteReply(msgs, m.ReplyTo)
		text = quote + text
		codeDoc := false
		for _, d := range m.Docs {
			codeDoc = codeDoc || needCodeDocRe.MatchString(d.Name)
			if doc != nil {
				text += "\n\n" + docBlock(d, doc(d))
			}
		}
		text += runsSummary(m.Runs) + schedulesSummary(m.Schedules)
		out = append(out, ChatMessage{Role: m.Role, Content: text, Images: imgOf[i], typed: typed, quote: quote, codeDoc: codeDoc, carried: m.Role == "user" && (len(m.Docs) > 0 || len(m.Images) > 0 || m.notWritten()), auto: m.Role == "user" && (m.Auto != "" || m.From != ""), reported: m.Picked || m.notWritten(), ownURLs: m.OwnURLs, notOwnURLs: m.NotOwnURLs})
		if m.Role == "user" && len(m.Threads) > 0 {
			out = append(out, ChatMessage{Role: "assistant", Content: "(A thread works on this; its result is reported below.)"})
		} else if m.Role == "user" && len(m.Tasks) > 0 {
			// The message was run as a task, not answered: say so, so the turns still alternate.
			out = append(out, ChatMessage{Role: "assistant", Content: "(Started as a task; its plan and result are shown to the user below this message.)"})
		}
	}
	return out
}

// historyChunk is the grid fitHistory cuts on: messages are dropped from the
// front in steps of this many (four turns).
const historyChunk = 8

// fitHistory keeps the system message and as many of the latest messages as
// fit about budget characters (the newest one always).
func fitHistory(msgs []ChatMessage, budget int) []ChatMessage {
	return fitHistoryIn(msgs, budget, budget)
}

// fitHistoryIn is fitHistory for a request that aims at budget characters and may take up to most.
func fitHistoryIn(msgs []ChatMessage, budget, most int) []ChatMessage {
	start := fitStart(msgs, budget, most)
	if start <= 1 {
		return msgs
	}
	return append([]ChatMessage{msgs[0]}, msgs[start:]...)
}

// histRoom is how many characters of budget the messages between the system message and the newest one may take.
// Those two being long (tools, a project's notes) may not push the conversation out: on a model with a context of 8,192 tokens it
// filled the budget by itself, and the model saw nothing but the newest message. So the conversation gets a third of the
// budget all the same, as long as the whole request stays within most: an answer with tools aims at half of what the
// context holds, so it has that to spare, and a plain answer has not.
func histRoom(msgs []ChatMessage, budget, most int) int {
	last := msgs[len(msgs)-1]
	fixed := len(msgs[0].Content) + len(last.Content) - len(last.excerpt) + 16
	most -= fixed + last.excerptRoom
	return max(min(budget-fixed, most), min(budget/3, most))
}

// fitStart is the index of the first message fitHistory keeps after the system
// message; 1 when everything fits.
func fitStart(msgs []ChatMessage, budget, most int) int {
	if len(msgs) <= 2 {
		return 1
	}
	room := histRoom(msgs, budget, most)
	used := 0
	start := len(msgs) - 1
	for i := start - 1; i >= 1; i-- {
		used += len(msgs[i].Content) + 16
		if used > room {
			break
		}
		start = i
	}
	if start > 1 {
		// Cut on a coarse grid, not at the exact message that fits: the same
		// start stays valid for several turns, so the node can keep reusing
		// its processed prompt instead of reading it all again each turn.
		// Where only a few messages fit, the grid is finer: the last exchange always stays when it fits.
		first := start
		for step := historyChunk; step > 1; step /= 2 {
			if at := 1 + (first-1+step-1)/step*step; len(msgs)-1-at >= min(2, len(msgs)-1-first) {
				start = at
				break
			}
		}
	}
	// Start with a user turn, as chat templates expect.
	for start < len(msgs)-1 && msgs[start].Role != "user" {
		start++
	}
	return start
}

// answerChatRun waits for a free node, runs the call and returns the assistant message.
// With askMem it also asks the same node for a fact to remember once the answer is in
// (memory.go); with run set it lets the model run code (chat_run.go).
func (c *Controller) answerChatRun(ctx context.Context, chatID, pref string, hist []ChatMessage, askMem bool, run *codeRunner, started func()) ChatMsg {
	need, note, abort := c.chatSwitch(ctx, chatID, pref, hist)
	if abort != nil {
		abort.Need = need
		return *abort
	}
	// The choice of the node has to know the need as well: a suitable model may be loaded, even for this very message.
	msg := c.answerChatNode(context.WithValue(ctx, chatNeedKey{}, need), chatID, pref, hist, askMem, run, started)
	msg.Need, msg.Note = need, joinNotes(note, msg.Note)
	return msg
}

// answerChatNode answers on a ready node (answerChatRun after any model switch).
func (c *Controller) answerChatNode(ctx context.Context, chatID, pref string, hist []ChatMessage, askMem bool, run *codeRunner, started func()) (res ChatMsg) {
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("answerChatNode", p)()
		}
		run.endTries(&res)
	}()
	ctx = withSearchOnce(ctx)
	acted, _ := ctx.Value(actedKey{}).(*actedFlag)
	if acted == nil {
		acted = &actedFlag{}
		ctx = context.WithValue(ctx, actedKey{}, acted)
	}
	skip := map[string]bool{}
	var dropped []string // labels of the nodes that dropped out, in order
	restarted := map[string]bool{}
	firstErr := "" // why the first node could not finish, when one dropped out
	partial := ""  // what a node that dropped out had written, for when no other can answer either
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			run.newTry()
		}
		msg, lost := c.answerChatOnce(ctx, chatID, pref, hist, askMem, run, started, skip)
		if lost != "" && acted.get() && ctx.Err() == nil {
			// A second try runs the whole answer again, tools included: the task would be started twice,
			// the command run twice on the server. So this one is not answered again without the person.
			msg.Error = strings.TrimRight(withoutErrCode(msg.Error), ". ") + ". " + notAnsweredAgain
			return msg
		}
		if msg.Error != "" {
			msg.Partial = firstNonEmpty(msg.Partial, partial)
			partial = msg.Partial
		}
		if lost == "" || attempt >= chatNodeRetries || ctx.Err() != nil {
			if msg.Error != "" && firstErr != "" && msg.Error != "stopped" {
				// No other node could answer either: say what happened to the
				// first one, not only why the next try failed, and claim no answer
				// "on another node" that never came.
				msg.Error = droppedOutError(firstErr, msg.Error, len(skip) > 0 && msg.Node != "")
				return msg
			}
			if msg.Error != "" { // stopped: nothing was answered, so nothing was answered again
				return msg
			}
			var notes []string
			for _, name := range dropped {
				if restarted[name] && name == msg.Node {
					notes = append(notes, fmt.Sprintf("%s restarted, so this was answered again once it was back.", name))
				} else {
					notes = append(notes, fmt.Sprintf("%s dropped out, so this was answered again on another node.", name))
				}
			}
			msg.Note = joinNotes(strings.Join(notes, " "), msg.Note)
			return msg
		}
		// The node dropped out (or could not answer). The chat is not lost: the
		// controller holds the whole conversation, so another node rebuilds the
		// prompt from it (only slower, without the first node's cache).
		name := c.nodeLabel(lost)
		if firstErr == "" {
			firstErr = msg.Error
		}
		dropped = append(dropped, name)
		c.mu.Lock()
		planned := c.restartingLocked(lost, time.Now())
		c.mu.Unlock()
		if planned {
			// Restarting on purpose (the Nodes page's Restart, or an update): it
			// comes back in a moment with its model, so it may answer again; the
			// wait for a node covers the gap (nodeMayBecomeReady).
			restarted[name] = true
			continue
		}
		skip[lost] = true
		if pref != "" && pref != "auto" && !strings.HasPrefix(pref, chatModelPref) {
			pref = "auto" // a pinned node that is gone cannot answer; any node can
		}
	}
}

// actedFlag records, for one answer over all its tries, that a tool call that changes something went
// ahead: the person said yes on its card, or Always allow or the connector's own setting let it through
// (cluster_tools.go, skills_chat.go, connectors.go). answerChatNode reads it before a retry.
type actedFlag struct{ v atomic.Bool }

type actedKey struct{}

// markActed notes on the answer ctx belongs to that an action went ahead. Outside a chat answer it does nothing.
func markActed(ctx context.Context) {
	if f, _ := ctx.Value(actedKey{}).(*actedFlag); f != nil {
		f.v.Store(true)
	}
}

func (f *actedFlag) get() bool { return f != nil && f.v.Load() }

// notAnsweredAgain follows the node's error when an answer is not retried because it had already acted.
const notAnsweredAgain = "It was not answered again on its own: this answer had already done something you allowed, and a second try would do it twice. Check what was done, then send the message again if you still need the answer."

// nodeConnOf is the node's current connection (nil when it is offline).
func (c *Controller) nodeConnOf(node string) *nodeConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLiveLocked(node).conn
}

// coolDownLost keeps other chats off a node that could not finish an answer
// for 15 seconds (as task calls do), but only while it is still on the
// connection the answer began on: then the node is up and its model is the
// trouble, and while llama-server restarts the node is not ready anyway. A
// node that went away is skipped while offline, and once it connects again it
// starts fresh. The old one minute on every drop made a one-node cluster wait
// out the minute after each node restart (systemd brings one back in seconds).
func (c *Controller) coolDownLost(node string, conn *nodeConn) {
	if conn != nil && c.nodeConnOf(node) == conn {
		c.coolDown(node, 15*time.Second)
		return
	}
	c.recordHealth(node, "problem")
}

// errNoOtherNode is what a retry says when the node that dropped out was the only one that could answer.
var errNoOtherNode = errors.New("no other node is ready to take over: load the model on a second node, or try again")

// droppedOutError is the error of an answer whose node dropped out and whose
// retry failed too: first is why the first node stopped, retry why the next try failed.
// otherTried says whether the retry ran on another node (false when it got none,
// and after a planned restart, when it waited for the same one).
func droppedOutError(first, retry string, otherTried bool) string {
	first = strings.TrimRight(withoutErrCode(first), ". ")
	retry = withoutErrCode(retry)
	switch {
	case retry == errNoOtherNode.Error():
		return first + ", and " + retry + ". Send it again once it is back."
	case otherTried:
		return first + ". Another node tried too: " + retry
	}
	return first + ", and then: " + retry
}

// errWords are the *ErrInfo codes that are plain words; the others are recognised by their underscore.
var errWords = map[string]bool{"busy": true, "cancelled": true, "exec": true, "internal": true, "lost": true, "oom": true, "timeout": true}

// withoutErrCode drops the "lost: " style code an *ErrInfo puts in front of its message.
func withoutErrCode(s string) string {
	code, msg, ok := strings.Cut(s, ": ")
	if !ok || !strings.Contains(code, "_") && !errWords[code] || strings.Trim(code, "abcdefghijklmnopqrstuvwxyz_") != "" {
		return s
	}
	return msg
}

// answerChatOnce is one try on one node. lost is that node's id when it could
// not answer for its own reasons (offline, model gone) and another node may.
func (c *Controller) answerChatOnce(ctx context.Context, chatID, pref string, hist []ChatMessage, askMem bool, run *codeRunner, started func(), skip map[string]bool) (res ChatMsg, lost string) {
	var want func(string) bool
	for _, m := range hist {
		if len(m.Images) > 0 {
			want = c.chatNodeVision // an image in the call needs a node that can read it
		}
	}
	noneErr := errNoVisionChat
	if len(skip) > 0 {
		inner := want
		want = func(id string) bool { return !skip[id] && (inner == nil || inner(id)) }
		noneErr = errNoOtherNode // the vision line would be wrong for a chat with no image
	}
	node, err := c.acquireChatNode(ctx, chatID, pref, want, noneErr, chatWait)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ChatMsg{Role: "assistant", Error: "stopped"}, ""
		}
		return ChatMsg{Role: "assistant", Error: explainErr(err)}, ""
	}
	defer c.releaseNode(node)
	conn := c.nodeConnOf(node)
	started()
	// The answer has its own time: what it spent in line does not count.
	ctx, cancel := context.WithTimeout(ctx, chatWait+chatTimeout)
	defer cancel()
	ctxTok := c.nodeCtx(node)
	maxOut := chatOutCap(ctxTok, c.nodeSpeed(node))
	name := c.nodeLabel(node)
	hist = append([]ChatMessage(nil), hist...)
	clipForContext(hist, max((ctxTok-maxOut)*3-len(hist[0].Content)-2000, 2000), (ctxTok-maxOut)*3) // a long document must still leave room
	// The last prompt this answer was made from and what came back, for the
	// memory question to carry on from.
	var sent InferenceSpec
	var sentOut *InferenceOutput
	var partial string // what a call that failed had written
	infer := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		if run != nil && run.onRun != nil {
			run.onRun("") // back to answering after a run
		}
		if isAside(ctx) { // a short question beside the answer (chat_run_again.go): not shown, and not what the answer was made from
			return c.runChatJob(ctx, node, name, c.withChatKV(chatID, node, spec), nil)
		}
		live := taskLive.begin("chat_"+chatID, "", "Chat", name, false)
		defer live.End()
		call := withPartial(func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
			return c.runChatJob(ctx, node, name, c.withChatKV(chatID, node, spec), live)
		}, live, &partial)
		out, err := withChatRepeatStop(call, live)(ctx, spec)
		if err == nil {
			partial = ""
		}
		if err == nil && out != nil {
			sent, sentOut = spec, out
		}
		return out, err
	}
	var thinkNote, contNote string
	infer = withThinkBudget(infer, maxOut, chatThinkBudget(maxOut, c.chatSpeed(node)), &thinkNote)
	infer = withAnswerAfterThinking(infer)
	infer = withAutoContinue(infer, ctxTok, maxOut, &contNote)
	var out *InferenceOutput
	var note string
	c.mu.Lock()
	loaded := ""
	if hb := c.peekLiveLocked(node).hb; hb != nil {
		loaded = hb.LoadedModel
	}
	c.mu.Unlock()
	if smallModel(loaded) {
		hist[0].Content = withoutOffers(ctx, hist[0].Content) // hist is this try's own copy: a retry on a bigger model still has them
	}
	pj := projectCtxFrom(ctx) // nil in a plain chat, which builds its request exactly as before projects had chats
	slow := pj == nil && c.chatSlowOn(chatID, node, loaded)
	if slow {
		hist[0].Content = withoutOffers(ctx, hist[0].Content) // its plain words still bring up a card, as on a small model
	}
	c.chatSw.touch(node, loaded)
	if hb := c.hbOf(node); hb != nil && hb.IdleUnloaded {
		c.setChatLoading(chatID, name)
		defer c.setChatLoading(chatID, "")
	}
	pre := stashBriefFrom(ctx)
	// The cluster tools (cluster_tools.go): what the owner may check or ask for. Small models get none.
	var ct *clusterTools
	if loadedModel := loaded; !smallModel(loadedModel) && !c.chatIsAgent(chatID) {
		clusterOn := c.clusterToolsOn()
		if ct = c.newClusterTools(chatID, pj == nil, node); ct != nil {
			ct.flag = outsideFrom(ctx) // what this answer reads through the tools marks it (not the history's mark)
			ct.noCluster = !clusterOn
			ct.conn = c.newConnectorTools(chatID, ct.user, lastUserText(hist)) // outside MCP servers: only for a node's model, never a cloud one
			ct.skills = c.newSkillTools(ct.uid, lastUserText(hist))            // skills_chat.go
			ct.skills.picked(ct, c.chatPickedSkill(chatID))
			if c.ownersTurn(ctx, chatID) {
				ct.recall = c.newRecallTools(ct.uid, chatID) // recall.go: only when the person turned it on, and only for their own turn
				ct.ssh = ct.admin && pj == nil               // ssh_chat.go: an admin's own turn in a plain chat
			}
			ct.short = slow
			if slow {
				if typed, opened := c.typedInChat(chatID); !opened {
					ct.holdBack(typed)
				}
			}
			if clusterOn || ct.conn != nil || ct.skills != nil || ct.recall != nil {
				ctx = context.WithValue(ctx, clusterKey{}, ct)
			} else {
				ct = nil
			}
		}
	}
	// The summary covers what the answer's own path will cut. Answers with tools
	// (cluster tools, Run code, a project conversation, local web search) go
	// through chatWithToolset, which keeps half the context for tool results.
	sumBudget := (ctxTok - maxOut) * 3
	if ct != nil || run != nil || pj != nil || (c.chatToolsOn() && !c.chatIsAgent(chatID)) {
		sumBudget /= 2
	}
	hist, sumNote := c.withSummary(ctx, chatID, node, hist, sumBudget, (ctxTok-maxOut)*3)
	// skills_background.go: notes next to the newest message, sized to this model. They go in ask, the request;
	// hist stays as the person wrote it, because the memory question reads it.
	ask := hist
	if bg := bgFrom(ctx); bg != nil {
		clusterOn := ct != nil && !ct.noCluster && !ct.held
		bg.start(smallModel(loaded), clusterOn, ct != nil && !ct.noCluster && !ct.heldRemote && (ct.sshOffered() || ct.apiOffered()))
		bg.model, bg.ctxTok, bg.tps, bg.used = strings.TrimSuffix(filepath.Base(loaded), ".gguf"), ctxTok, c.nodeSpeed(node), chatChars(hist)
		if last := len(hist) - 1; last > 0 && hist[last].Role == "user" {
			if t := c.bgForMessage(bg, (ctxTok-maxOut)*3); t != "" {
				ask = append([]ChatMessage(nil), hist...)
				ask[last].Content = bgDefang(ask[last].Content) // an attached document cannot pose as notes
				ask[last].addOwn(t)                             // after the message; keeps the person's own part marked, for the chat cache
				bg.setNotes(t)
			}
		}
	}
	out, note, err = c.chatAnswer(ctx, chatID, infer, loaded, ask, pre, ctxTok, maxOut, run, ct, pj)
	note = joinNotes(note, thinkNote)
	note = joinNotes(note, contNote)
	note = joinNotes(note, sumNote)
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		if err == nil && out != nil { // stopped while the answer was being carried on: the first part is whole
			partial = strings.TrimSpace(plainText(out.Text) + partial)
		}
		return ChatMsg{Role: "assistant", Node: name, Error: "stopped", Partial: partial, Runs: run.done(), Reads: readsOf(pj, ct)}, ""
	case err != nil:
		if isNodeProblem(err) {
			lost = node
			c.mu.Lock()
			planned := c.restartingLocked(node, time.Now())
			c.mu.Unlock()
			if !planned { // a planned restart is no fault of the node's (plannedRestartLocked)
				c.coolDownLost(node, conn)
			}
		}
		// Without the "inference_failed: " style code in front: the person reads it.
		shown := err.Error()
		if ei := (*ErrInfo)(nil); errors.As(err, &ei) && ei.Message != "" {
			shown = ei.Message
		}
		return ChatMsg{Role: "assistant", Node: name, Error: shown, Partial: partial, Note: note, Runs: run.done(), Reads: readsOf(pj, ct)}, lost
	}
	text := plainText(out.Text)
	if out.FinishReason == repeatFinish {
		note = joinNotes(note, repeatNote)
	}
	if out.FinishReason == "length" && (strings.TrimSpace(text) != "" || strings.TrimSpace(out.Reasoning) != "") {
		text = cutOffText(text)
	}
	if out.shortened && note == "" {
		note = historyShortNote
	}
	cut := out.FinishReason == "length" && strings.TrimSpace(out.Text) != ""
	msg := ChatMsg{Role: "assistant", Text: text, Node: name, Model: out.Model, TPS: out.TokensPerSec, Note: note, Prompt: out.PromptTokens, Cached: out.CachedTokens, Cut: cut, Think: out.Reasoning, ThinkS: out.ThinkSecs, Reads: readsOf(pj, ct)}
	c.noteChatNode(chatID, node, out.Model, out.PromptTokens)
	if run != nil {
		msg.Runs = run.done()
	}
	if strings.TrimSpace(msg.Text) == "" && len(msg.Runs) == 0 {
		// Nothing to show: say so rather than save a blank answer the person cannot tell from a hang.
		msg.Text, msg.Error = "", blankAnswerError(out, len(msg.Reads) > 0)
		return msg, ""
	}
	if askMem && (outsideFrom(ctx).get() || pj.tainted() || (ct != nil && ct.isTainted()) || chatOutside(c.getChat(chatID))) {
		// The memory question is asked on the prompt of this answer (memoryOnChat), and that prompt holds outside
		// text: a page, a connector's reply or another machine's output could word the "fact" itself, and a
		// remembered fact is in every later chat. No suggestion from such an answer.
		askMem = false
	}
	if askMem && out.FinishReason != repeatFinish {
		// Counted here, where it is asked: an answer that failed, was stopped or was not a node's uses up no try.
		if ch := c.getChat(chatID); ch != nil {
			ch.mu.Lock()
			ch.MemTries++
			ch.mu.Unlock()
		}
		// Only what the person typed goes in the list of "the owner's messages": not an attached document, a page
		// from a link or a quoted answer, which the content also holds, and not a message Outpost wrote for them.
		// (When the question rides on the answer's prompt, memoryOnChat, the model still sees the conversation,
		// attachments included: accepted for the person's own files, since nothing is saved without their click.)
		owner := typedTexts(hist)
		plain := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
			ctx = withoutCapture(ctx)
			// Carry on from the prompt the node just read, so it reads nothing
			// again and the chat keeps its slot and its cache. Not when that prompt
			// came with tool definitions: the model's template writes those near
			// the start, so a prompt without them shares almost nothing with it,
			// and the node saves and brings back the chat's cache around this
			// question instead.
			//
			// When the prompt came with tool definitions, the question carries the
			// same definitions with tool use switched off, because the model's
			// template writes them near the start and a prompt without them would
			// share almost nothing with the chat's. Whether a model's template
			// keeps them in the prompt then is checked from the answer (memRide).
			from, said, same := fitHistory(hist, (ctxTok-maxOut)*3), text, false
			withTools := len(sent.Tools) > 0
			// With tools it must also fit: that prompt, its answer and the question
			// (the shorter prompt below always fits), and the node must report what
			// it reused (an attached server does not).
			hb := c.hbOf(node)
			if !bgFrom(ctx).added() && len(sent.Messages) > 0 && sentOut != nil && strings.TrimSpace(sentOut.Text) != "" && len(sentOut.ToolCalls) == 0 &&
				(!withTools || (c.memRide.ok(node, sentOut.Model) && hb != nil && hb.Engine == "" &&
					sentOut.PromptTokens+sentOut.OutputTokens+chatChars(spec.Messages)/3+spec.Params.MaxTokens+256 <= ctxTok)) {
				from, said, same = sent.Messages, sentOut.Text, true
			}
			spec, on := memoryOnChat(spec, from, said)
			if !on || !same {
				return c.runInferenceJob(ctx, node, spec, "Chat: memory", 2*time.Minute)
			}
			if withTools {
				spec.Tools, spec.Params.ToolChoice = sent.Tools, json.RawMessage(`"none"`)
			}
			spec = c.withChatKVSide(chatID, node, spec)
			out, err := c.runInferenceJob(ctx, node, spec, "Chat: memory", 2*time.Minute)
			if withTools && err == nil && out != nil {
				c.memRide.note(node, sentOut.Model, sentOut.PromptTokens, out.CachedTokens)
				if t := strings.TrimSpace(out.Text); strings.HasPrefix(t, "<") || strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
					o := *out
					o.Text = "" // a tool call written out as text is not a fact to remember
					out = &o
				}
			}
			return out, err
		}
		ask := func(ctx context.Context) string {
			return suggestMemory(ctx, plain, owner, c.mem().forScope(c.chatOwnerOf(chatID), pj.memScope()))
		}
		if slow {
			msg.askLater = ask
		} else {
			msg.Suggest = ask(ctx)
		}
	}
	return msg, ""
}

// readsOf is the chips under an answer: what the project tools looked at and what the cluster tools did.
func readsOf(pj *projectCtx, ct *clusterTools) []string {
	return append(pj.notes(), ct.allNotes()...)
}

// cutOffText marks an answer that hit the length limit. With no answer text at
// all, a thinking model spent the whole limit on its thinking, which is worth saying.
func cutOffText(text string) string {
	if strings.TrimSpace(text) == "" {
		return "…(the model used the whole length limit thinking and wrote no answer. Ask again, ask for a shorter answer, or pick a model that thinks less.)"
	}
	return text + cutOffMark
}

// cutOffMark ends an answer that stopped at the length limit; it is shown, but
// not sent back to the model.
const cutOffMark = "\n\n…(cut off at the length limit)"

// chatModelPref is the start of a chat's node choice that means "this model, on
// any free node that has it loaded" (the chat picker's grouped cards).
const chatModelPref = "model:"

// acquireModelNode reserves a free slot on a ready node: pref "auto" (or "")
// takes the strongest free node, a node id waits for that node, and model
// (when set) only accepts nodes with that model loaded. It gives up after wait.
func (c *Controller) acquireModelNode(ctx context.Context, pref, model string, wait time.Duration) (string, error) {
	var want func(string) bool
	switch {
	case model != "" && (pref == "" || pref == "auto"):
		pref = chatModelPref + model
	case model != "":
		want = func(id string) bool { return c.chatNodeModel(id) == model }
	}
	return c.acquireNodeWhere(ctx, pref, want, fmt.Errorf("no ready node has %s loaded: load it on the Nodes page, or pick another model", model), wait)
}

// modelBackWait is how long after a node connects a chat waits for the model
// it had to be loaded back, before treating it as a node with no model. A variable so that tests need not wait.
var modelBackWait = 2 * time.Minute

// nodesBackWait is how long after its own start the controller expects the nodes it has not heard from yet: a node
// that lost the controller tries again at least every 15 seconds.
const nodesBackWait = 20 * time.Second

// errNoNodeOnline is what a chat says at once when no node is connected with a
// model loaded (nodes that are only busy are waited for instead).
var errNoNodeOnline = errors.New("no node has a model ready: none is online with a model loaded. Open the Nodes page to connect a node and load a model (the setup checklist on the Chat page lists the steps)")

// modelComingBackLocked is the model a node loads back when it is restarting on purpose, or has just
// connected again (autoload, or a pool re-forming), or when the controller itself has only just started: its saved load settings name it. "" for any other
// node. The caller holds c.mu.
func (c *Controller) modelComingBackLocked(id string, now time.Time) string {
	n := c.nodes[id]
	if n == nil || n.LoadPrefs == nil || n.LoadPrefs.Name == "" {
		return ""
	}
	if c.restartingLocked(id, now) {
		return n.LoadPrefs.Name
	}
	nc := c.peekLiveLocked(id).conn
	if nc != nil && now.Sub(nc.since) < modelBackWait {
		return n.LoadPrefs.Name
	}
	if c.notHeardYetLocked(id, now) {
		return n.LoadPrefs.Name
	}
	return ""
}

// notHeardYetLocked: the controller has only just started and may still hear from this node. A node that sleeps does
// not come by itself: it is woken for the request (wakeSleepersFor). c.mu must be held.
func (c *Controller) notHeardYetLocked(id string, now time.Time) bool {
	return now.Sub(c.began) < nodesBackWait && c.peekLiveLocked(id).conn == nil && c.peekLiveLocked(id).lastSeen.IsZero() &&
		!c.asleepLocked(id)
}

// chatNodeModel is the model a chat can count on from a node: the one its heartbeat shows, or, while
// that shows none because the node is restarting or loading its model back, the one that comes back.
// The tests a chat puts on a node (this model, a model that reads images) use it, so a node counted by
// nodeMayBecomeReady as worth waiting for is not then thrown out for having no model at the moment.
func (c *Controller) chatNodeModel(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.chatNodeModelLocked(id)
}

func (c *Controller) chatNodeModelLocked(id string) string {
	if hb := c.peekLiveLocked(id).hb; hb != nil && hb.LoadedModel != "" {
		return hb.LoadedModel
	}
	return c.modelComingBackLocked(id, time.Now())
}

// nodesWithModel keeps the nodes chatNodeModel names model for, asking for the lock once.
func (c *Controller) nodesWithModel(ids []string, model string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(ids, func(id string) bool { return c.chatNodeModelLocked(id) != model })
}

// chatNodeVision is nodeVision for picking a chat's node: it also counts the model that is loading back.
func (c *Controller) chatNodeVision(id string) bool {
	name := c.chatNodeModel(id)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.models[name]
	return name != "" && m != nil && m.hasVision() && !c.noPicturesLocked(id, name)
}

// nodeMayBecomeReady reports whether any connected, unpaused node with a model
// loaded fits pref and want. Such a node that is not ready right now is only
// cooling down, rendering or starting up, so a short wait can pay off; with
// none, no wait can.
func (c *Controller) nodeMayBecomeReady(pref string, want func(string) bool) bool {
	c.mu.Lock()
	var ids []string
	now := time.Now()
	for id := range c.nodes {
		hb := c.peekLiveLocked(id).hb
		// A node that is restarting (asked from the Nodes page, or into an
		// update) is away for a moment and loads its model again: wait for it
		// too, so a one-node cluster does not answer "no node is online". Its
		// last heartbeat before it went shows no model (it stopped llama-server
		// first), so its saved load settings say whether one comes back.
		restarting := c.modelComingBackLocked(id, now) != ""
		if hb != nil && hb.Paused || (hb == nil || hb.LoadedModel == "") && !restarting {
			continue
		}
		if online := c.peekLiveLocked(id).conn != nil; !online && !restarting {
			continue
		}
		if pref != "" && pref != "auto" && id != pref {
			continue
		}
		ids = append(ids, id)
	}
	c.mu.Unlock()
	for _, id := range ids {
		if want == nil || want(id) {
			return true
		}
	}
	return false
}

// acquireNodeWhere is acquireModelNode with any test on the node (nil takes
// every ready node); noneErr is what it says when no ready node passes it.
func (c *Controller) acquireNodeWhere(ctx context.Context, pref string, want func(string) bool, noneErr error, wait time.Duration) (string, error) {
	spot := c.line.join(lineUser(ctx))
	defer c.leaveLine(spot)
	return c.acquireInLine(ctx, spot, pref, want, noneErr, wait, nil)
}

// acquireInLine is acquireNodeWhere for a call that already has its place in the line (fairline.go). It gives up when
// the line has not moved for wait, or in any case after lineLongest(wait). order, when given, says which free node is
// taken first.
func (c *Controller) acquireInLine(ctx context.Context, spot *lineSpot, pref string, want func(string) bool, noneErr error, wait time.Duration, order func([]string) []string) (string, error) {
	picked := pref
	model, byModel := strings.CutPrefix(pref, chatModelPref)
	also := want // what is left to ask of a node that has the model
	if byModel {
		// "model:<name>": any free node that has this model loaded.
		pref, noneErr = "auto", fmt.Errorf("no ready node has %s loaded: load it on the Nodes page, or pick another model", model)
		inner := want
		want = func(id string) bool { return c.chatNodeModel(id) == model && (inner == nil || inner(id)) }
	}
	asked := want // before what Auto adds to it
	if !byModel {
		also, want = c.autoWant(pref, also), c.autoWant(pref, want)
	}
	start, tell, told := time.Now(), linePlaceFrom(ctx), -1
	for {
		woke := c.nodeWake.wait() // before the look, so a heartbeat or a released slot in between still wakes us
		ready := c.workerNodes()
		if byModel {
			ready = c.nodesWithModel(ready, model)
		}
		var cands []string
		for _, id := range ready {
			if pref != "" && pref != "auto" && id != pref {
				continue
			}
			if also != nil && !also(id) {
				continue
			}
			cands = append(cands, id)
		}
		if order != nil {
			cands = order(cands)
		}
		c.wantNodes(spot, cands)
		for _, id := range cands {
			if c.takeSlot(spot, id) {
				return id, nil
			}
		}
		if n := c.line.place(spot); n != told {
			told = n
			tell(n)
		}
		if len(cands) == 0 && !c.nodeMayBecomeReady(pref, want) && !c.wakeSleepersFor(picked, also) {
			// Nothing online could answer, so waiting only hides the problem.
			if err := c.pickedNodeAway(pref); err != nil {
				return "", err
			}
			if !byModel && prefAuto(pref) && noneErr != errNoOtherNode {
				if err := c.onlyByHand(asked); err != nil {
					return "", err
				}
			}
			if asked != nil && noneErr != nil {
				return "", noneErr
			}
			return "", errNoNodeOnline
		}
		if now := time.Now(); now.Sub(c.line.movedAt(spot)) > wait || now.Sub(start) > lineLongest(wait) {
			switch {
			case len(cands) == 0 && asked != nil: // one was expected all along (nodeMayBecomeReady)
				return "", &askAgainErr{noneErr, retryLoading}
			case len(cands) == 0 && pref != "" && pref != "auto":
				return "", errors.New("that node is offline, paused or has no model ready: check it on the Nodes page, or pick another")
			case len(cands) == 0:
				return "", &askAgainErr{errors.New("no node has a model ready; load one on the Nodes page"), retryLoading}
			}
			return "", &askAgainErr{fmt.Errorf("every node was busy for %s: try again later, or load the model on another node", time.Since(start).Round(time.Second)), retrySoon}
		}
		c.awaitTurn(ctx, spot, woke, 500*time.Millisecond)
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}
}

// pickedNodeAway says why the one node that was picked cannot answer, when it is offline, paused or has no model.
// Other nodes may well be online with a model, so errNoNodeOnline would be wrong.
func (c *Controller) pickedNodeAway(pref string) error {
	if pref == "" || pref == "auto" || slices.Contains(c.workerNodes(), pref) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[pref]
	if n == nil {
		return errors.New("the node picked here was removed: pick another model")
	}
	why := "has no model ready: load one on the Nodes page"
	hb := c.peekLiveLocked(pref).hb
	switch {
	case c.peekLiveLocked(pref).conn == nil:
		why = "is offline: connect it again"
	case hb != nil && hb.PausedBy == "battery":
		why = "is a laptop on battery: plug it in"
	case hb != nil && hb.PausedBy == "heat":
		why = "is too hot to work: let it cool down"
	case hb != nil && hb.Paused:
		why = "is paused: resume it on the Nodes page"
	}
	return fmt.Errorf("%s %s, or pick another model", displayName(n), why)
}

// chatRoomLocked says whether owner may have one more chat; the caller holds c.chatMu. The limit is per person
// and counts what the sidebar shows: archived chats and project threads are left out, so archiving frees room
// and one person cannot use up everyone's. A second, much higher limit covers the whole store.
func (c *Controller) chatRoomLocked(owner string, thread bool) error {
	if len(c.chats) >= maxChatsStore {
		return errors.New("the controller holds too many chats; delete some first")
	}
	if thread {
		return nil
	}
	n := 0
	for _, ch := range c.chats {
		if ch.Owner != owner || ch.ParentID != "" { // ParentID changes only under chatMu (handleChatMeta), Owner never
			continue
		}
		archived := false
		if ch.mu.TryLock() { // a chat that is busy right now counts as active; never wait for it here
			archived = ch.Archived
			ch.mu.Unlock()
		}
		if !archived {
			n++
		}
	}
	if n >= maxChats {
		return errors.New("too many chats; archive or delete some first")
	}
	return nil
}

// chatAnswer produces one answer on a node's model, by the path the chat's settings call for: a project
// conversation, Run code, local web search, or a plain answer (with the cluster tools when ct is set).
// pre is the stash passages for the newest message; ct and pj may be nil.
func (c *Controller) chatAnswer(ctx context.Context, chatID string, infer inferFn, loaded string, hist []ChatMessage, pre string, ctxTok, maxOut int, run *codeRunner, ct *clusterTools, pj *projectCtx) (out *InferenceOutput, note string, err error) {
	ran := false
	// A chat an MCP tool started (start_chat) gets no web search: its prompt was written by an outside
	// coding tool, the tool is told the chat is free and local, so nothing of it goes to a paid cloud
	// model and its answer is offered no web tools.
	agent := c.chatIsAgent(chatID)
	webOn := c.chatToolsOn() && !agent
	if agent && run != nil {
		run.noWeb = true
	}
	// Web search by a cloud model (Settings) comes before the answer, as a brief. It is looked up once,
	// whether the answer then runs code or not: Run code is on in new chats and must not switch the
	// search off. It is asked before the stash passages join the message, so those never go to the cloud.
	cloudBrief := func() string {
		if agent {
			return ""
		}
		brief, n2 := c.searchBriefOnce(ctx, chatID, hist)
		note = joinNotes(note, n2)
		if brief != "" { // web text from a cloud search is in this answer (AT-6)
			outsideFrom(ctx).set()
			if ct != nil {
				ct.setTainted()
			}
		}
		return brief
	}
	briefed := false
	if strings.TrimSpace(pre) != "" && len(hist) > 0 && hist[len(hist)-1].Role == "user" {
		// Passages of the person's saved documents go with the newest message: text they brought in, not text they typed.
		hist = append([]ChatMessage(nil), hist...)
		hist[len(hist)-1].carried = true
	}
	if run != nil && pj == nil && !webOn { // with local search, the search tools are in the run toolset
		hist, briefed = withSearchBrief(hist, cloudBrief()), true
	}
	if pj != nil {
		// A project conversation: the stash passages and the project's tasks and files go after the
		// newest message, so the prompt before it stays the same from turn to turn.
		hist, pre = withSearchBrief(hist, strings.TrimSpace(pre+"\n\n"+pj.state)), ""
	} else if run != nil || webOn {
		hist, pre = withSearchBrief(hist, pre), "" // local paths: nothing leaves the cluster
	}
	if run != nil && pj == nil {
		var n2 string
		out, n2, ran, err = c.answerWithRun(ctx, infer, loaded, hist, ctxTok, maxOut, run)
		note = joinNotes(note, n2)
	}
	switch {
	case pj != nil:
		var n2 string
		out, n2, err = c.answerWithProject(ctx, infer, loaded, hist, ctxTok, maxOut, run, pj)
		note = joinNotes(note, n2)
	case ran:
	case webOn:
		var n2 string
		out, n2, err = c.answerWithWeb(ctx, infer, loaded, hist, ctxTok, maxOut)
		note = joinNotes(note, n2)
	default:
		if !briefed { // otherwise it is in hist already
			hist = withSearchBrief(hist, cloudBrief())
		}
		hist = withSearchBrief(hist, pre)
		if ct != nil {
			var st *webStats
			out, st, err = c.chatWithToolset(ctx, infer, hist, ctxTok, maxOut, chatToolset{})
			if errors.Is(err, errAgentUnsupported) {
				out, err = nil, nil // this model cannot call tools: answer plainly
			} else {
				note = joinNotes(note, st.note())
			}
		}
		if out == nil && err == nil {
			out, err = infer(ctx, InferenceSpec{Messages: fitHistory(hist, (ctxTok-maxOut)*3), Params: InferenceParams{MaxTokens: maxOut}})
		}
	}
	return out, note, err
}
