package main

// Project threads. The project chat (the conversation in the middle of the project page, the
// project's ConvChatID) answers quick questions itself and sends work that needs its own
// back-and-forth to a thread: a project conversation with ParentID set to the project chat.
// The model decides, by writing a [start thread] block (like [start task]); a model that never
// writes one simply answers everything in the project chat. The page opens a new thread in the
// right pane. A thread cannot start threads of its own.

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxChatThreads = 3 // threads one answer may start

var (
	threadBlockRe = newActionBlock("start thread", true)
	threadTitleRe = regexp.MustCompile(`(?im)^\s*title\s*:\s*(.+?)\s*$`)
	threadBriefRe = regexp.MustCompile(`(?is)^\s*brief\s*:\s*`)
	// threadSynonymRe matches tags a model writes instead of [start thread], such as [review thread].
	// "to thread" is not in the list: that is a different block.
	threadSynonymRe = regexp.MustCompile(`(?i)(\[|<)\s*(/?)\s*(?:review|task|research|new|open|create|begin)[ _\-]*thread\s*(\]|>)`)
)

// projectThreadGuidance is added to the project chat's system prompt.
const projectThreadGuidance = `
This is the project chat: answer quick questions here briefly. For work that needs its own back-and-forth (reviewing code, investigating, designing, a long explanation), start a thread, a separate conversation beside this one, instead of answering at length:
[start thread]
Title: the goal in three to six words, starting with a verb
Brief: what the thread has to do, what helps it, and what to report back
[/start thread]
At most 3 per answer; say in one line what you started. Use [start task] when files should change; a task and research get a thread of their own too.
You coordinate: the owner talks to you, the threads do the work, and you tell the owner what came out of it. Never say that work is done before a thread has reported it, and never claim more than it reported.
When a request can be read in more than one way, take the likeliest, say in one sentence which one you took, and start; ask first only if a wrong guess would be costly.
The owner also writes in the threads. That is answered there and shown to you in the thread list: do not repeat or answer it here, but keep to it, and tell another thread if it changes that thread's work.
Before you start a thread, check the thread list: if one already covers it, send that thread a message instead.
` + askGuidance + threadBlockHints

// askGuidance: a question written like this becomes a card with buttons (splitAsk).
const askGuidance = `When you need a decision from the owner, end your answer with one question and two to four choices, each on its own line, with the best one marked. Ask only when the choice is really theirs:
Which format should the report use?
A. PDF (recommended): looks the same everywhere
B. Word: they can edit it
`

// projectInThreadGuidance is added to a thread's system prompt.
const projectInThreadGuidance = `
This is a thread of the project chat: work on the brief in its first message and answer in full. Do not write [start thread] blocks. When the brief asks for a review, an investigation or an explanation, your answer is the result: do not start a task for it, suggest changes in words.
The project chat reads your answer and tells the owner about it, so begin with the outcome. The owner can also write to you here directly: then answer the owner, and what they say here goes before older notes from the project chat. When a task you started finishes, say what was done and how it was checked.
` + askGuidance

type threadBlock struct {
	title, brief string
	own          []FwdMsg // the owner's message, when it is not in the project chat yet (Task mode)
	part         bool     // the owner's message was split over more than one thread
}

// splitThreadBlocks takes the [start thread] blocks out of an answer. A block with no "Title:" line
// is named after its first words.
func splitThreadBlocks(text string) (string, []threadBlock) {
	text = threadSynonymRe.ReplaceAllString(text, "${1}${2}start thread${3}")
	var out []threadBlock
	for _, m := range threadBlockRe.FindAllStringSubmatch(text, -1) {
		body := strings.TrimSpace(m[1])
		if body == "" || len(out) >= maxChatThreads {
			continue
		}
		title := ""
		if t := threadTitleRe.FindStringSubmatchIndex(body); t != nil {
			title = strings.TrimSpace(body[t[2]:t[3]])
			body = strings.TrimSpace(body[:t[0]] + body[t[1]:])
		}
		body = strings.TrimSpace(threadBriefRe.ReplaceAllString(body, ""))
		if body == "" {
			body = title
		}
		if body == "" {
			continue
		}
		if title == "" {
			title = chatTitle(body)
		}
		out = append(out, threadBlock{title: clip(oneLine(title), 80), brief: clip(body, maxChatMsgChars)})
	}
	rest := strings.TrimSpace(threadBlockRe.ReplaceAllString(text, ""))
	rest = regexp.MustCompile(`\n{3,}`).ReplaceAllString(rest, "\n\n")
	return rest, out
}

func (ch *Chat) projectID() string {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.ProjectID
}

func (ch *Chat) parentID() string {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.ParentID
}

// mainChatID is the project chat's id ("" before the first message).
func (p *Project) mainChatID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ConvChatID
}

// claimProjectChat makes chatID the project chat when the project has none (a new project's first
// conversation), or when its chat was deleted.
func (c *Controller) claimProjectChat(projectID, chatID string) {
	p := c.getProject(projectID)
	if p == nil {
		return
	}
	convCreateMu.Lock()
	defer convCreateMu.Unlock()
	if ch := c.getChat(chatID); ch != nil && !owns(ch.Owner, p.Owner) { // a person the project is shared with: their own project chat
		// The chat list holds a chat (ch.mu) while it asks its project for the project chat (p.mu), so p.mu must never
		// be held while looking a chat up: read, look up, then write (convCreateMu keeps this one at a time).
		p.mu.Lock()
		cur := p.MemberChats[ownerID(ch.Owner)]
		p.mu.Unlock()
		if cur == "" || c.getChat(cur) == nil {
			p.mu.Lock()
			if p.MemberChats == nil {
				p.MemberChats = map[string]string{}
			}
			p.MemberChats[ownerID(ch.Owner)] = chatID
			p.mu.Unlock()
		}
		_ = p.save()
		return
	}
	if cur := p.mainChatID(); cur != "" && c.getChat(cur) != nil {
		return
	}
	p.mu.Lock()
	p.ConvChatID = chatID
	p.mu.Unlock()
	if err := p.save(); err != nil {
		log.Printf("project %s: could not save the project chat: %v", projectID, explainErr(err))
	}
}

// ensureMainChat gives a project that has conversations but no project chat one: its oldest
// conversation that is not a thread. Projects made since conversations moved onto the Chat engine
// have none recorded.
func (c *Controller) ensureMainChat(projectID string) {
	p := c.getProject(projectID)
	if p == nil {
		return
	}
	if cur := p.mainChatID(); cur != "" && c.getChat(cur) != nil {
		return
	}
	var best *Chat
	var bestAt time.Time
	for _, ch := range c.allChats() {
		ch.mu.Lock()
		ok := ch.ProjectID == projectID && ch.ParentID == "" && owns(ch.Owner, p.Owner) // the owner's own, never a member's
		at := ch.Created
		ch.mu.Unlock()
		if ok && (best == nil || at.Before(bestAt)) {
			best, bestAt = ch, at
		}
	}
	if best != nil {
		c.claimProjectChat(projectID, best.ID)
	}
}

// startProjectThreads starts one thread per block from the project chat parentID: a new
// conversation of the project with the brief as its first message, answered by the same choice
// of model as the message that started it, also one picked for that message only (a paid model
// then answers the whole thread, within the spending caps). It returns the new threads' ids.
func (c *Controller) startProjectThreads(p *Project, parentID string, blocks []threadBlock, outside bool) ([]string, error) {
	var ids []string
	for _, b := range blocks {
		ch, err := c.makeThread(p, parentID, b, "", outside)
		if err != nil {
			return ids, err
		}
		ch.mu.Lock()
		c.beginAnswerLocked(ch, nil, 0) // unlocks ch.mu
		ids = append(ids, ch.ID)
	}
	return ids, nil
}

// makeThread makes one thread of the project chat parentID with the brief as its first message, not answered yet.
// node answers it; "" is the choice of the message being answered now.
func (c *Controller) makeThread(p *Project, parentID string, b threadBlock, node string, outside bool) (*Chat, error) {
	par := c.getChat(parentID)
	if par == nil {
		return nil, errors.New("the project chat is gone")
	}
	beside := c.workingBeside(p, par)
	par.mu.Lock()
	node = firstNonEmpty(node, par.answerNode, par.Node)
	parent := par.ParentID
	now := time.Now()
	ch := &Chat{ID: newID("chat"), Owner: par.Owner, Title: b.title, ProjectID: p.ID, ParentID: parentID,
		RunCode: par.RunCode, NetOpen: par.NetOpen, Instructions: par.Instructions, Stashes: append([]string(nil), par.Stashes...),
		Created: now, Updated: now, dir: c.chatsDir()}
	msg := ChatMsg{ID: newID("m"), Role: "user", From: threadFrom, Outside: outside, At: now}
	files, words := threadFiles{}, b.own
	if words == nil {
		files, words = filesForThread(par.Messages, b.brief), forwarded(par.Messages)
	}
	msg.handOver(words, b.brief, b.part)
	msg.OwnURLs = par.ownURLsIn(msg.Text)
	par.mu.Unlock()
	if parent != "" {
		return nil, errThreadInThread
	}
	if node == chatResearch || node == "" {
		node = chatPlanner
	}
	ch.Node = node
	// The files are copied before anyone can see the thread, so it is never answered or deleted half way.
	var failed []string
	msg.Docs, msg.Images, failed = ch.takeFiles(par, msg.ID, files)
	if len(failed) > 0 { // the thread is told, so it asks for them instead of guessing
		msg.addNote("(Attached to the owner's message but not passed on: " + strings.Join(failed, ", ") + ".)")
	}
	if beside != "" {
		msg.addNote(beside)
	}
	ch.Messages = []ChatMsg{msg}
	c.chatMu.Lock()
	if err := c.chatRoomLocked(ch.Owner, true); err != nil {
		c.chatMu.Unlock()
		c.dropChatFiles(ch.ID)
		return nil, err
	}
	c.chats[ch.ID] = ch
	c.chatMu.Unlock()
	return ch, nil
}

const maxBeside = 5 // working threads a new one is told about

// workingBeside tells a new thread which others of its project work right now, so that it leaves their part alone: it
// cannot see them. "" when none does.
func (c *Controller) workingBeside(p *Project, par *Chat) string {
	par.mu.Lock()
	uid := par.Owner
	par.mu.Unlock()
	works, names := c.threadWorks(p, uid), []string(nil)
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		if threadStateLocked(th, works[th.ID]) == "working" && len(names) < maxBeside {
			names = append(names, strconv.Quote(oneLine(th.Title)))
		}
		th.mu.Unlock()
	}
	if len(names) == 0 {
		return ""
	}
	return "(Also being worked on in other threads now: " + strings.Join(names, ", ") + ". Leave the files and decisions of that work to them.)"
}

const threadLastOutside = "(not shown here: it used text from the web or another outside source; read_thread shows it)"

// projectThreadsState lists the project's newest threads for the project chat, after the owner's newest
// message: id, state (working, waiting on the owner, answered) and the latest answer, longer for the
// newest few. An answer that used text from outside is not shown, only that there is one: this list is in every prompt of
// the project chat, and one web page read by one thread would otherwise hold every plan until the owner approves it.
// read_thread shows such an answer and marks what is written from it.
func (c *Controller) projectThreadsState(p *Project, uid string) string {
	type row struct {
		title, id, state, last, doing, owner string
		at                                   time.Time
	}
	works := c.threadWorks(p, uid)
	var rows []row
	for _, ch := range c.projectThreads(p, uid) {
		ch.mu.Lock()
		r := row{title: ch.Title, id: ch.ID, state: threadStateLocked(ch, works[ch.ID]), at: ch.Updated, owner: ownerInThreadLocked(ch)}
		if ch.Resolved {
			r.state += ", resolved by the owner"
		}
		if ch.Busy != "" {
			r.doing = threadDoingLocked(ch, time.Now())
		} else if w := works[ch.ID]; w.needs || w.working {
			r.doing = w.line
			if w.outside {
				r.doing = threadLastOutside
			}
		}
		for i := len(ch.Messages) - 1; i >= 0; i-- {
			if m := ch.Messages[i]; m.Role == "assistant" && m.Error == "" && m.Text != "" {
				r.last = m.Text
				if recentOutsideLocked(ch) || docsFromWeb(ch.Messages) {
					r.last = threadLastOutside
				}
				break
			}
		}
		ch.mu.Unlock()
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		return ""
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })
	if len(rows) > maxThreadListed {
		rows = rows[:maxThreadListed]
	}
	var b strings.Builder
	b.WriteString("\nThreads in this project (newest first):\n")
	for i, r := range rows {
		fmt.Fprintf(&b, "- %s (%s) [%s]\n", r.title, r.id, r.state)
		if r.doing != "" {
			fmt.Fprintf(&b, "  now: %s\n", r.doing)
		}
		if r.owner != "" {
			fmt.Fprintf(&b, "  the owner wrote there: %s\n", clip(oneLine(r.owner), 300))
		}
		if r.last != "" {
			n := 400
			if i < maxThreadFull {
				n = 1200
			}
			fmt.Fprintf(&b, "  latest answer: %s\n", clip(oneLine(r.last), n))
		}
	}
	return b.String()
}

// projectThreadText is the thread rule for a conversation's system prompt: how to start threads in
// the project chat, how to work in a thread. nil (the old single project conversation) gets the
// project chat's rule.
func projectThreadText(ch *Chat) string {
	if ch == nil {
		return projectThreadGuidance
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return projectThreadTextLocked(ch)
}

func projectThreadTextLocked(ch *Chat) string {
	if ch.ParentID != "" {
		return projectInThreadGuidance
	}
	return projectThreadGuidance
}
