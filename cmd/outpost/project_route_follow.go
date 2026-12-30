package main

// Follow-ups that name a thread by its work: "That review should cover the LICENSE file as well."
//
// On a real cluster the routing model chose the right thread for that sentence every time, but was only 45% sure, so
// its pick was not used, and a 30B coder model never passed the message on: it started a second thread, or told the
// owner that the file had been covered. Two weak signs that agree are enough: the owner's wording tells the review
// something and one thread fits (meantThread), and the routing model's first choice is that same thread, however sure
// it is. Neither is good enough alone (testing/decision_probe/followups.json: 79 messages with the model's answers,
// checked by TestFollowUpNumbers).

import (
	"regexp"
	"strings"
)

const (
	threadWorkNoun = `(?:the|that|this|your|my|our)\s+((?:[\w-]+\s+){0,2}?)(review|audit|investigation|analysis|write[- ]?up|assessment|evaluation|research)`
	thingsToPutIn  = `(?:include|cover|add|put|leave|skip|mention|drop|keep)`
)

var (
	// tellsWorkRe are the ways to tell a review something. Statements about it ("the review found ...") and questions
	// ("what did the review find?") are not among them.
	tellsWorkRe = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^` + threadWorkNoun + `\s+(?:should|must|needs?|ought to|has to|could|can)\b`),
		regexp.MustCompile(`(?i)^(?:can|could)\s+` + threadWorkNoun + `\s+\S`),
		regexp.MustCompile(`(?i)^(?:i(?:'d| would) like|i want|have|let|get|make sure|extend)\s+` + threadWorkNoun + `\s+\S`),
		regexp.MustCompile(`(?i)^` + thingsToPutIn + `\s.*\s(?:in|to|from|of|for)\s+` + threadWorkNoun + `[\s.!]*$`),
		regexp.MustCompile(`(?i)^(?:(?:and\s+)?(?:one more|another) thing\s+)?for\s+` + threadWorkNoun + `\s*[:,]\s*\S`),
	}
	leadVerbRe = regexp.MustCompile(`(?i)^(?:make sure|` + thingsToPutIn + `)\b`)
	// tellsMoreRe: more than one sentence, another time, or work beside the review.
	tellsMoreRe = regexp.MustCompile(`(?i)[.?!;]\s+\S|\b(?:every (?:day|night|week|month|time)|daily|nightly|weekly|monthly|repeat(?:ed)?|saved?|stop|cancel(?:led)?|wait|first build|once|when|until|before|after|later|tomorrow|threads?|tasks?)\b`)
	// askInfoRe is a request for an answer, not something to pass on.
	askInfoRe = regexp.MustCompile(`(?i)\?\s*$|^(?:tell|give|show|send) me\b|^(?:summari[sz]e|explain|list|what|which|who|how|why|when|where|is|are|did|does|do|was|has|have you)\b`)

	// workTitleRe is how the title of a thread doing such work reads: it is mostly the owner's request.
	workTitleRe = map[string]*regexp.Regexp{
		"review":        regexp.MustCompile(`(?i)\breview`),
		"audit":         regexp.MustCompile(`(?i)\baudit`),
		"investigation": regexp.MustCompile(`(?i)\b(?:investigat|look(?:ing)? into)`),
		"analysis":      regexp.MustCompile(`(?i)\banaly[sz]`),
		"writeup":       regexp.MustCompile(`(?i)\bwrit(?:e|ing)[- ]?up`),
		"assessment":    regexp.MustCompile(`(?i)\bassess`),
		"evaluation":    regexp.MustCompile(`(?i)\bevaluat`),
		"research":      regexp.MustCompile(`(?i)\bresearch`),
	}
)

// tellsWork reports whether msg tells a review or the like something, and which: its kind (a key of workTitleRe) and
// the words that say more about it ("parser" in "the parser review").
func tellsWork(msg string) (kind, about string, ok bool) {
	msg = strings.TrimSpace(msg)
	msg = msg[len(politeRe.FindString(msg)):]
	if tellsMoreRe.MatchString(msg) || buildWordRe.MatchString(leadVerbRe.ReplaceAllString(msg, "")) {
		return "", "", false
	}
	for _, re := range tellsWorkRe {
		if m := re.FindStringSubmatch(msg); m != nil {
			kind = strings.NewReplacer("-", "", " ", "").Replace(strings.ToLower(m[2]))
			return kind, strings.TrimSpace(m[1]), true
		}
	}
	return "", "", false
}

// fitsWork reports whether a thread with this title does the work of that kind.
func fitsWork(title, kind, about string) bool {
	re := workTitleRe[kind]
	return re != nil && re.MatchString(title) && (about == "" || namedByWords(about, title))
}

// meantThread is the thread msg tells something without naming it, when exactly one of the person's threads fits.
func (c *Controller) meantThread(p *Project, uid, msg string) *Chat {
	kind, about, ok := tellsWork(msg)
	if !ok {
		return nil
	}
	var found *Chat
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		title := th.Title
		th.mu.Unlock()
		if !fitsWork(title, kind, about) {
			continue
		}
		if found != nil {
			return nil
		}
		found = th
	}
	return found
}

// notPassedOn is the line put above an answer in the project chat that did nothing with a message meant for a thread.
// Local models then claim that the thread did it ("the LICENSE file was included in that analysis"). pk is the routing
// model's pick, or nil. "" when the message was not meant for a thread, and for Regenerate: the answer it replaces may
// have sent the message.
func (c *Controller) notPassedOn(p *Project, ch *Chat, owner string, pk *routePick) string {
	ch.mu.Lock()
	again := len(ch.PendingAlts) > 0
	ch.mu.Unlock()
	if again || ch.parentID() != "" {
		return ""
	}
	title := ""
	uid := c.chatOwnerOf(ch.ID)
	if th := c.meantThread(p, uid, owner); th != nil {
		th.mu.Lock()
		title = th.Title
		th.mu.Unlock()
	} else if pk != nil && pk.choice == "thread" && !askInfoRe.MatchString(strings.TrimSpace(owner)) {
		if justGoRe.MatchString(strings.TrimSpace(owner)) && c.threadAtWork(p, uid, pk.threadID) {
			return "" // "Yes, start that task now." while it runs: there is nothing to pass on, and the line would read as if nothing had started
		}
		title = pk.title
	}
	if title == "" {
		return ""
	}
	return "**Nothing was sent to the thread \"" + mdPlain(title) + "\".** To pass your message on, open the thread and write it there."
}

// justGoRe is a message that only says to go ahead, with nothing in it that a thread would have to be told.
var justGoRe = regexp.MustCompile(`(?i)^` + politeWords + `(?:yes|ok|okay|sure|go ahead|go for it|do (?:it|that|this)|(?:start|begin|build|run)(?: (?:it|that|this|working|(?:on )?(?:the|that|this) (?:task|work|job)))?)(?:[ ,]+(?:please|now))*[.!]*$`)

// threadAtWork reports whether the thread is answering or a task of it is being worked on, and it does not wait for the person.
func (c *Controller) threadAtWork(p *Project, uid, id string) bool {
	w := c.threadWorks(p, uid)[id]
	th := c.getChat(id)
	if th == nil || w.needs {
		return false
	}
	th.mu.Lock()
	defer th.mu.Unlock()
	return w.working || th.Busy != ""
}
