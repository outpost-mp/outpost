package main

// A report that needs no second model call. When every thread on a report ran work that ended with its tests passed
// (or with none to run), nothing is left open and the owner asked for no further step, the project chat shows the
// threads' answers, or for a thread that only ran a task what Outpost knows of it, as they are: a second paid answer would say nearly the same, and its cost grows with the chat's length. In doubt the
// project chat's model is asked, as before: it is also what starts a next step. The project chat keeps the answers in
// its history, so later answers there know what was done.

import (
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// postedAnswerLen is how much of a lone thread's answer the post carries; the rest is in the thread.
const postedAnswerLen = 1500

var (
	// laterStepRe: the owner's words name an order of steps, so something may wait for this result.
	laterStepRe = regexp.MustCompile(`(?i)\b(?:then|after|afterwards?|once|next|finally|lastly|first(?:ly)?|second(?:ly)?|before|until|followed by|step \d|also|as well|when(?:ever)? (?:it|that|this|they|both|you|the)\b)`)
	// englishRe: words the list above can be trusted with. A message without one is not judged.
	englishRe = regexp.MustCompile(`(?i)\b(?:the|a|an|to|and|in|on|of|it|for|with|add|fix|make|write)\b`)
	// listItemRe: a line of a list, which may be a list of steps.
	listItemRe = regexp.MustCompile(`(?m)^\s*(?:[-*•+]|\d+[.)])\s+`)
	// promisedRe: the project chat said it would do something more itself. reportsRe: except telling the owner.
	promisedRe = regexp.MustCompile(`(?i)\bI(?:'ll| will| can| am going to|'m going to)\b`)
	reportsRe  = regexp.MustCompile(`(?i)[^.!?\n]*\bI(?:'ll| will) (?:report|tell you|let you know|summari[sz]e|post|share|update you)\b(?: (?:back|what|when|once|here|as soon as))?[^.!?,;\n]{0,40}[.!]?`)
	// stagedRe: the project chat started only part of what was asked, so more may wait for this result.
	stagedRe = regexp.MustCompile(`(?i)\b(?:start(?:ing)? with|later|separately|separate task|follows?|the rest|another|remaining)\b`)
	// leftOpenRe: a thread's answer that leaves something to the owner, or to a next step.
	leftOpenRe = regexp.MustCompile(`(?i)\b(?:let me know|tell me|if you(?:'d| would)? (?:like|want|prefer)|you (?:may|might|could|should|can decide|need to|will need)|your (?:call|choice|decision)|up to you|decide|next step|still (?:need|to do|missing|fail)|not (?:yet|done|run|tested|implemented|included)|remaining|left to|could not|couldn't|cannot|can't|unable|skipped|todo)\b`)
	codeSpanRe = regexp.MustCompile("(?s)```.*?(?:```|$)|`[^`\n]*`")
)

// oneStep reports whether what the owner asked can be read as one piece of work.
func oneStep(s string) bool {
	if parts, _ := numberedParts(s); len(parts) > 0 {
		return false
	}
	return strings.TrimSpace(s) == "" || englishRe.MatchString(s) && !laterStepRe.MatchString(s) && len(listItemRe.FindAllString(s, -1)) < 2
}

// nothingLeft reports whether a report can be posted as it is: "" if so, and else why the project chat's model is
// asked, for the log. The caller holds no lock.
func (c *Controller) nothingLeft(parent string, items []threadReport, post *StatusPost) string {
	if post == nil || post.Needs+post.Failed > 0 || post.More > 0 {
		return "something waits or failed"
	}
	pc := c.getChat(parent)
	if pc == nil {
		return "no chat"
	}
	since := time.Now() // when the oldest of these threads was briefed
	for _, it := range items {
		th := c.getChat(it.id)
		if th == nil {
			return "not a thread"
		}
		th.mu.Lock()
		if len(th.Messages) > 0 && th.Messages[0].At.Before(since) {
			since = th.Messages[0].At
		}
		th.mu.Unlock()
	}
	pc.mu.Lock()
	pid, owner := pc.ProjectID, pc.Owner
	whole := allStarted(pc.Messages)
	// A chat already carrying on is in the middle of several steps.
	steps, asked, quiet := autoSteps(pc.Messages), askedForNoMore(pc.Messages, since), onlyReported(pc.Messages)
	deleted := pc.deleted
	pc.mu.Unlock()
	p := c.getProject(pid)
	switch {
	case deleted || p == nil || c.accountOff(owner):
		return "no chat"
	case steps != 0 && !quiet:
		return "the chat is in the middle of several steps"
	case !asked:
		return "the owner or the chat named a further step"
	}
	works := c.threadWorks(p, owner)
	done := 0
	for _, si := range post.Items {
		if si.State == "working" { // reported when it ends
			continue
		}
		done++
		if si.Kind != "thread" || si.State != "done" || si.Check != "" || works[si.ID].last == nil || works[si.ID].unclean {
			return "the work needs a look"
		}
	}
	if done != len(items) {
		return "the list does not match the report"
	}
	for _, it := range items {
		th, w := c.getChat(it.id), works[it.id]
		if th == nil || it.task != nil || it.needs || it.errText != "" || strings.TrimSpace(it.text) == "" {
			return "not a thread's result"
		}
		th.mu.Lock()
		last := lastAnswerLocked(th)
		busy := th.Busy != ""
		oneOnly := true
		for _, m := range th.Messages {
			for _, f := range m.Fwd {
				oneOnly = oneOnly && (oneStep(f.Text) || slices.Contains(whole, f.ID))
			}
		}
		th.mu.Unlock()
		said := it.text
		switch {
		case busy:
			return "the thread is answering"
		case !oneOnly:
			return "the owner named a further step"
		case taskOnly(it, last, w): // nothing was said of it: the post is written from the task
			if said = w.found; said == "" && len(w.files) == 0 {
				return "there is nothing to show"
			}
			if len(items) > 1 && utf8.RuneCountInString(said) > 2*statusLineLen {
				return "several findings are too long for a line each"
			}
		case last.Text != it.text || last.At.Before(w.lastAt): // equal: a clock that ticks slowly, as on Windows
			return "the thread has not said how the work ended"
		}
		if bare := codeSpanRe.ReplaceAllString(said, ""); strings.Contains(bare, "?") || leftOpenRe.MatchString(bare) {
			return "the answer leaves something open"
		}
	}
	return ""
}

// taskOnly reports whether a thread's report is the record of the task it started, and no answer of its model.
func taskOnly(it threadReport, last ChatMsg, w threadWork) bool {
	return it.worked && w.last != nil && last.Text == startedWorkLine && last.Text != it.text && slices.Contains(last.Tasks, w.last.ID) && !last.At.After(w.lastAt)
}

// askedForNoMore reports whether nothing the owner or the project chat wrote, from the exchange that led to the work
// (since) on, names a further step. The chat's lock is held.
func askedForNoMore(msgs []ChatMsg, since time.Time) bool {
	whole := allStarted(msgs)
	for i := len(msgs) - 1; i >= 0; i-- {
		switch m := msgs[i]; {
		case m.Role == "user" && m.Auto == "" && m.From == "":
			if !oneStep(m.Text) && !slices.Contains(whole, m.ID) {
				return false
			}
			if !m.At.After(since) {
				return true
			}
		case m.Role == "assistant" && m.Status == nil && m.Heard == nil:
			said := reportsRe.ReplaceAllString(m.Text, "")
			// Where the answer started the work, "I'll add it" speaks of that work. A step after it still counts.
			started := len(m.Threads)+len(m.Tasks) > 0
			if slices.Contains(whole, newestOwn(msgs[:i])) {
				// All that was asked is started: "after the first task the README is wrong" is no step, "after it I'll fix it" is.
				said = strings.Join(slices.DeleteFunc(saidSentences(said), func(x string) bool { return !promisedRe.MatchString(x) }), "\n")
			}
			promises := len(promisedRe.FindAllString(said, -1))
			if started {
				promises-- // the one that speaks of what it started
				if stagedRe.MatchString(said) {
					return false
				}
			}
			if promises > 0 || laterStepRe.MatchString(said) {
				return false
			}
		}
	}
	return false
}

var (
	// bareLeadRe: what stands before the points only counts them: "Two separate tasks please:". Anything else may be work.
	bareLeadRe = regexp.MustCompile(`(?i)^\W*(?:(?:hi|hello|ok|okay|please|now|and|do|i have|here are|there are|for you|the|these|two|three|four|five|a|few|some|more|small|separate|different|things?|tasks?|changes?|points?)\b\W*)*$`)
	pointRe    = regexp.MustCompile(`(?i)(?:^|[.;:!?\n]\s*|\band )(?:first|second|third|fourth)(?:ly)?\b(?:,? and separately)?[,:]`)
)

// allStarted are the ids of the owner's messages that ask for several numbered things ("1. … 2. …", "First, … Second,
// …"), each a single step, whose answer started a thread for each of them: no later step waits for a result.
func allStarted(msgs []ChatMsg) (ids []string) {
	for i, m := range msgs {
		if m.Role != "user" || m.Auto != "" || m.From != "" || m.ID == "" || i+1 >= len(msgs) {
			continue
		}
		next := msgs[i+1]
		started := len(next.Threads) - len(next.SentTo)
		parts, lead := numberedParts(m.Text)
		if len(parts) == 0 {
			if at := pointRe.FindAllStringIndex(m.Text, -1); len(at) > 1 {
				lead = m.Text[:at[0][0]]
				for k, x := range at {
					end := len(m.Text)
					if k+1 < len(at) {
						end = at[k+1][0]
					}
					parts = append(parts, m.Text[x[1]:end])
				}
			}
		}
		if next.Role == "assistant" && len(parts) > 1 && started >= len(parts) && bareLeadRe.MatchString(lead) && !slices.ContainsFunc(parts, func(s string) bool { return !oneStep(s) }) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// newestOwn is the id of the newest message that the owner wrote.
func newestOwn(msgs []ChatMsg) string {
	for _, m := range slices.Backward(msgs) {
		if m.Role == "user" && m.Auto == "" && m.From == "" {
			return m.ID
		}
	}
	return ""
}

// onlyReported: since the owner last wrote, the answers to reports started nothing and passed nothing on.
func onlyReported(msgs []ChatMsg) bool {
	for i, m := range slices.Backward(msgs) {
		if m.Role == "user" && m.Auto == "" && m.From == "" {
			return true
		}
		if m.Role == "assistant" && len(m.Threads)+len(m.Tasks)+len(m.Schedules) > 0 && i > 0 && msgs[i-1].Auto != "" {
			return false
		}
	}
	return true
}

// postedAnswer is a thread's answer as far as a post carries it: whole paragraphs, and no half of a code block.
func postedAnswer(text string) string {
	text = strings.TrimSpace(text)
	r := []rune(text)
	if len(r) <= postedAnswerLen {
		return text
	}
	cut := string(r[:postedAnswerLen])
	if i := strings.LastIndex(cut, "\n\n"); i > 0 {
		cut = cut[:i]
	} else {
		cut += "…"
	}
	if strings.Count(cut, "```")%2 == 1 {
		cut = cut[:strings.LastIndex(cut, "```")]
	}
	return strings.TrimSpace(cut) + "\n\n(The full answer is in the thread.)"
}

// fillAnswers puts into the list what each thread answered, or what its task wrote and found.
func (c *Controller) fillAnswers(post *StatusPost, items []threadReport) {
	var works map[string]threadWork
	if pc := c.getChat(items[0].id); pc != nil {
		pc.mu.Lock()
		pid, owner := pc.ProjectID, pc.Owner
		pc.mu.Unlock()
		if p := c.getProject(pid); p != nil {
			works = c.threadWorks(p, owner)
		}
	}
	for i := range post.Items {
		for _, it := range items {
			si := &post.Items[i]
			th := c.getChat(it.id)
			if si.ID != it.id || th == nil {
				continue
			}
			th.mu.Lock()
			last := lastAnswerLocked(th)
			th.mu.Unlock()
			text, record := it.text, taskOnly(it, last, works[it.id])
			if record {
				text, si.Line = works[it.id].found, works[it.id].result
				if f := works[it.id].files; len(f) > 0 {
					si.Line = strings.TrimSpace(si.Line + " Files written: " + fewOf(slices.Compact(sortedCopy(f))) + ".")
				}
			}
			switch {
			case strings.TrimSpace(text) == "":
			case len(items) == 1:
				post.Summary += "\n\n" + postedAnswer(text)
				if !record {
					si.Line = ""
				}
			default:
				line := clip(oneLine(stripMarks(mdLinkRe.ReplaceAllString(text, "$1"))), 2*statusLineLen)
				if record {
					line = si.Line + " " + line // the result and the files stay
				}
				si.Line = line
			}
		}
	}
}

// postAsItIs posts the list with the threads' own answers, without a model, if nothing is left (nothingLeft): a lone
// answer under the list's summary, several each on its line. It waits until the project chat is free and looks again
// then, as what was said there meanwhile may name a next step. false: the model is to be asked.
func (c *Controller) postAsItIs(parent string, items []threadReport) bool {
	for ; ; time.Sleep(continuePoll) {
		ch := c.getChat(parent)
		if ch == nil {
			return false
		}
		ch.mu.Lock()
		busy, n := ch.Busy != "", len(ch.Messages)
		ch.mu.Unlock()
		post := c.statusPostFor(parent, items)
		if why := c.nothingLeft(parent, items, post); why != "" {
			log.Printf("project chat %s: the report goes to the model: %s", parent, why)
			return false
		}
		if busy {
			continue
		}
		c.fillAnswers(post, items)
		ch.mu.Lock()
		if ch.Busy != "" || len(ch.Messages) != n || ch.deleted {
			ch.mu.Unlock()
			continue
		}
		m := ChatMsg{ID: newID("m"), Role: "assistant", Text: post.plainText(), Status: post, Outside: post.outside, At: time.Now()}
		ch.Messages = append(ch.Messages, m)
		ch.Updated = m.At
		ch.saveLocked()
		ch.mu.Unlock()
		taskLive.changed("chat_" + parent)
		return true
	}
}
