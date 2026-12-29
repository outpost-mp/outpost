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
Title: short name
Brief: the owner's request in full and what to report back
[/start thread]
At most 3 per answer; say in one line what you started. Use [start task] when files should change.
Before you start a thread, check the thread list: if one already covers it, send that thread a message instead.
` + threadBlockHints

// projectInThreadGuidance is added to a thread's system prompt.
const projectInThreadGuidance = `
This is a thread of the project chat: work on the brief in its first message and answer in full. Do not write [start thread] blocks. When the brief asks for a review, an investigation or an explanation, your answer is the result: do not start a task for it, suggest changes in words.
`

type threadBlock struct{ title, brief string }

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
	par := c.getChat(parentID)
	if par == nil {
		return nil, errors.New("the project chat is gone")
	}
	par.mu.Lock()
	owner, node, parent, runCode, instr := par.Owner, firstNonEmpty(par.answerNode, par.Node), par.ParentID, par.RunCode, par.Instructions
	netOpen := par.NetOpen
	stashes := append([]string(nil), par.Stashes...)
	own := make([][]string, len(blocks))
	files := make([]threadFiles, len(blocks))
	for i, b := range blocks {
		own[i] = par.ownURLsIn(b.brief)
		files[i] = filesForThread(par.Messages, b.brief)
	}
	par.mu.Unlock()
	if parent != "" {
		return nil, errors.New("a thread cannot start threads")
	}
	if node == chatResearch || node == "" {
		node = chatPlanner
	}
	var ids []string
	for i, b := range blocks {
		now := time.Now()
		ch := &Chat{ID: newID("chat"), Owner: owner, Title: b.title, Node: node, ProjectID: p.ID, ParentID: parentID,
			RunCode: runCode, NetOpen: netOpen, Instructions: instr, Stashes: stashes, Created: now, Updated: now, dir: c.chatsDir()}
		// The files are copied before anyone can see the thread, so it is never answered or deleted half way.
		msg := ChatMsg{ID: newID("m"), Role: "user", Text: b.brief, From: threadFrom, OwnURLs: own[i], Outside: outside, At: now}
		var failed []string
		msg.Docs, msg.Images, failed = ch.takeFiles(par, msg.ID, files[i])
		if len(failed) > 0 { // the thread is told, so it asks for them instead of guessing
			msg.Text += "\n\n(Attached to the owner's message but not passed on: " + strings.Join(failed, ", ") + ".)"
		}
		c.chatMu.Lock()
		if err := c.chatRoomLocked(owner, true); err != nil {
			c.chatMu.Unlock()
			c.dropChatFiles(ch.ID)
			return ids, err
		}
		c.chats[ch.ID] = ch
		c.chatMu.Unlock()
		ch.mu.Lock()
		ch.Messages = append(ch.Messages, msg)
		c.beginAnswerLocked(ch, nil, 0) // unlocks ch.mu
		ids = append(ids, ch.ID)
	}
	return ids, nil
}

const threadLastOutside = "(not shown here: it used text from the web or another outside source; read_thread shows it)"

// projectThreadsState lists the project's newest threads for the project chat, after the owner's newest
// message: id, state (working, waiting on the owner, answered) and the latest answer, longer for the
// newest few. An answer that used text from outside is not shown, only that there is one: this list is in every prompt of
// the project chat, and one web page read by one thread would otherwise hold every plan until the owner approves it.
// read_thread shows such an answer and marks what is written from it.
func (c *Controller) projectThreadsState(p *Project, uid string) string {
	type row struct {
		title, id, state, last, doing string
		at                            time.Time
	}
	needs := c.threadsNeedingOwner(p, uid)
	var rows []row
	for _, ch := range c.projectThreads(p, uid) {
		ch.mu.Lock()
		r := row{title: ch.Title, id: ch.ID, state: threadStateLocked(ch, needs[ch.ID]), at: ch.Updated}
		if ch.Busy != "" {
			r.doing = threadDoingLocked(ch, time.Now())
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
