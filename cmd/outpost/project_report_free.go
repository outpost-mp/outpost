package main

// A report that needs no second model call. When every thread on a report ran work that ended with its tests passed,
// its answer leaves nothing open and the owner asked for no further step, the project chat shows the threads' answers
// as they are: a second paid answer would say nearly the same, and its cost grows with the chat's length. In doubt the
// project chat's model is asked, as before: it is also what starts a next step. The project chat keeps the answers in
// its history, so later answers there know what was done.

import (
	"regexp"
	"strings"
	"time"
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
	// leftOpenRe: a thread's answer that leaves something to the owner, or to a next step.
	leftOpenRe = regexp.MustCompile(`(?i)\b(?:let me know|tell me|if you(?:'d| would)? (?:like|want|prefer)|you (?:may|might|could|should|can decide|need to|will need)|your (?:call|choice|decision)|up to you|decide|next step|still (?:need|to do|missing|fail)|not (?:yet|done|run|tested|implemented|included)|remaining|left to|could not|couldn't|cannot|can't|unable|skipped|todo)\b`)
	codeSpanRe = regexp.MustCompile("(?s)```.*?(?:```|$)|`[^`\n]*`")
)

// oneStep reports whether what the owner asked can be read as one piece of work.
func oneStep(s string) bool {
	return strings.TrimSpace(s) == "" || englishRe.MatchString(s) && !laterStepRe.MatchString(s) && len(listItemRe.FindAllString(s, -1)) < 2
}

// nothingLeft reports whether a report can be posted as it is. The caller holds no lock.
func (c *Controller) nothingLeft(parent string, items []threadReport, post *StatusPost) bool {
	if post == nil || post.Needs+post.Failed+post.Working > 0 || post.More > 0 || len(post.Items) != len(items) {
		return false
	}
	pc := c.getChat(parent)
	if pc == nil {
		return false
	}
	since := time.Now() // when the oldest of these threads was briefed
	for _, it := range items {
		th := c.getChat(it.id)
		if th == nil {
			return false
		}
		th.mu.Lock()
		if len(th.Messages) > 0 && th.Messages[0].At.Before(since) {
			since = th.Messages[0].At
		}
		th.mu.Unlock()
	}
	pc.mu.Lock()
	pid, owner := pc.ProjectID, pc.Owner
	// A chat already carrying on is in the middle of several steps.
	ok := !pc.deleted && autoSteps(pc.Messages) == 0 && askedForNoMore(pc.Messages, since)
	pc.mu.Unlock()
	p := c.getProject(pid)
	if !ok || p == nil || c.accountOff(owner) {
		return false
	}
	works := c.threadWorks(p, owner)
	for _, si := range post.Items {
		if si.Kind != "thread" || si.State != "done" || si.Check != "" || works[si.ID].last == nil || works[si.ID].unclean {
			return false
		}
	}
	for _, it := range items {
		th, w := c.getChat(it.id), works[it.id]
		if th == nil || it.task != nil || it.needs || it.errText != "" || strings.TrimSpace(it.text) == "" {
			return false
		}
		if bare := codeSpanRe.ReplaceAllString(it.text, ""); strings.Contains(bare, "?") || leftOpenRe.MatchString(bare) {
			return false
		}
		th.mu.Lock()
		last := lastAnswerLocked(th)
		// The thread's own words on how the work ended, not an older answer beside a later task.
		ok := th.Busy == "" && last.Text == it.text && !last.At.Before(w.lastAt) // equal: a clock that ticks slowly, as on Windows
		for _, m := range th.Messages {
			for _, f := range m.Fwd {
				ok = ok && oneStep(f.Text)
			}
		}
		th.mu.Unlock()
		if !ok {
			return false
		}
	}
	return true
}

// askedForNoMore reports whether nothing the owner or the project chat wrote, from the exchange that led to the work
// (since) on, names a further step. The chat's lock is held.
func askedForNoMore(msgs []ChatMsg, since time.Time) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		switch m := msgs[i]; {
		case m.Role == "user" && m.Auto == "" && m.From == "":
			if !oneStep(m.Text) {
				return false
			}
			if !m.At.After(since) {
				return true
			}
		case m.Role == "assistant" && m.Status == nil && m.Heard == nil:
			said := reportsRe.ReplaceAllString(m.Text, "")
			if promisedRe.MatchString(said) || laterStepRe.MatchString(said) {
				return false
			}
		}
	}
	return false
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
		if !c.nothingLeft(parent, items, post) {
			return false
		}
		if busy {
			continue
		}
		for i := range post.Items {
			for _, it := range items {
				switch si := &post.Items[i]; {
				case si.ID != it.id:
				case len(items) == 1:
					post.Summary, si.Line = post.Summary+"\n\n"+postedAnswer(it.text), ""
				default:
					si.Line = clip(oneLine(stripMarks(mdLinkRe.ReplaceAllString(it.text, "$1"))), 2*statusLineLen)
				}
			}
		}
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
