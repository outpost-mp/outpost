package main

// A report that needs no second model call. When every thread on a report ran work that ended with its tests passed,
// its answer leaves nothing open and the owner asked for no further step, the project chat shows the threads' answers
// as they are: a second paid answer would say nearly the same, and its cost grows with the chat's length. In doubt the
// project chat's model is asked, as before: it is also what starts a next step. The project chat keeps the answers in
// its history, so later answers there know what was done.

import (
	"regexp"
	"strings"
)

// postedAnswerLen is how much of a lone thread's answer the post carries; the rest is in the thread.
const postedAnswerLen = 1500

var (
	// laterStepRe: the owner's words name an order of steps, so something may wait for this result.
	laterStepRe = regexp.MustCompile(`(?i)\b(?:then|after|afterwards?|once|next|finally|lastly|first(?:ly)?|second(?:ly)?|before|until|followed by|step \d|also|as well|when(?:ever)? (?:it|that|this|they|both|you|the)\b)`)
	// englishRe: words the list above can be trusted with. A message without one is not judged.
	englishRe = regexp.MustCompile(`(?i)\b(?:the|a|an|to|and|in|on|of|it|for|with|add|fix|make|write)\b`)
	// promisedRe: the project chat said it would go on.
	promisedRe = regexp.MustCompile(`(?i)\b(?:then|after (?:that|this|which)|afterwards?|next step|followed by|step 2)\b`)
	// leftOpenRe: a thread's answer that leaves something to the owner, or to a next step.
	leftOpenRe = regexp.MustCompile(`(?i)\b(?:let me know|tell me|if you(?:'d| would)? (?:like|want|prefer)|you (?:may|might|could|should|can decide|need to|will need)|your (?:call|choice|decision)|up to you|decide|next step|still (?:need|to do|missing|fail)|not (?:yet|done|run|tested|implemented|included)|remaining|left to|could not|couldn't|cannot|can't|unable|skipped|todo)\b`)
	codeSpanRe = regexp.MustCompile("(?s)```.*?(?:```|$)|`[^`\n]*`")
)

// oneStep reports whether what the owner asked can be read as one piece of work.
func oneStep(s string) bool {
	return strings.TrimSpace(s) == "" || englishRe.MatchString(s) && !laterStepRe.MatchString(s) && len(listMarkRe.FindAllString(s, -1)) < 2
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
	pc.mu.Lock()
	pid, owner := pc.ProjectID, pc.Owner
	ok := autoSteps(pc.Messages) == 0 && askedForNoMore(pc.Messages) // a chat already carrying on is in the middle of several steps
	pc.mu.Unlock()
	p := c.getProject(pid)
	if !ok || p == nil {
		return false
	}
	works := c.threadWorks(p, owner)
	for _, si := range post.Items {
		if si.Kind != "thread" || si.State != "done" || si.Check != "" || !works[si.ID].passed {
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
		ok := th.Busy == "" && last.Text == it.text && last.At.After(w.lastAt)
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

// askedForNoMore reports whether neither the owner's last message in the project chat nor what was answered since names
// a further step. The chat's lock is held.
func askedForNoMore(msgs []ChatMsg) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		switch m := msgs[i]; {
		case m.Role == "user" && m.Auto == "" && m.From == "":
			return oneStep(m.Text)
		case m.Role == "assistant" && m.Status == nil && m.Heard == nil && promisedRe.MatchString(m.Text):
			return false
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

// postAsItIs posts the list with the threads' own answers, without a model: a lone one under the list's summary,
// several each on its line.
func (c *Controller) postAsItIs(parent string, items []threadReport) {
	c.postWhenFree(parent, func() *ChatMsg {
		post := c.statusPostFor(parent, items) // each time: the wait may have been long
		if post == nil {
			return nil
		}
		for i := range post.Items {
			for _, it := range items {
				if si := &post.Items[i]; si.ID != it.id || si.State != "done" {
					continue
				} else if len(items) == 1 {
					post.Summary, si.Line = post.Summary+"\n\n"+postedAnswer(it.text), ""
				} else {
					si.Line = clip(oneLine(stripMarks(mdLinkRe.ReplaceAllString(it.text, "$1"))), 2*statusLineLen)
				}
			}
		}
		return &ChatMsg{Text: post.plainText(), Status: post, Outside: post.outside}
	})
}
