package main

// Work that the project chat plans by itself starts by itself (autoApproveHold in tasks_plan.go). When the owner asked
// for a plan, the plan is what they get: it waits until they approve it. Their words say so (asksForPlan), or the
// model that wrote the task marks it, which also covers languages the words do not. Small models mark plain orders too:
// the mark is left out when the owner's words are English and hold nothing like a plan or a wait (mayWantPlan). In doubt
// it counts, and the reason says that the model took it so.

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	planOnlyHold   = "you asked for a plan, so nothing is built until you approve it"
	planOnlyHint   = ` When the owner asks for a plan and not yet for the work, start the task all the same with "Plan only" as its first line: its plan then waits for their approval. Never write that line for work they simply ask for.`
	planMarkedHold = "the chat's model took your words as a wish to see the plan first. If you only want the work done, start it"
)

// noBuildPat: words that hold back the work itself. When unsure it holds: a plan that waits costs a click, work that was
// not wanted costs more. "Not yet", "until" or "without my ok" hold whatever is named. Without such a word, "don't build
// it" holds, while "don't change the README", "don't write any tests", "don't change the code" and "without changing it"
// only limit work that is asked for.
const (
	noVerb  = `\b(?:do not|don'?t|don’t) `
	anyVerb = `(?:build|implement|code|write|start|change|do)`
	// stopHere: the clause ends, or goes on with something that does not narrow it.
	stopHere = `(?:\s*(?:[.!?;:,()\[\]*_"'”…—–\n]|$)|\s+-\s|\s+(?:at all|or|and|for this)\b)`
	notYet   = `(?:yet|until|till|unless|before|without (?:my|me)|so (?:that )?i can|for now|right now|just now|now|first|today|and wait)\b`
	allOfIt  = `(?:anything|any (?:work|code|files|changes))`

	noBuildPat = noVerb + anyVerb + `\b[^.!?;,\n]{0,60}?\b` + notYet +
		`|` + noVerb + `(?:build|implement|code) (?:it|this|that|any|anything|the)\b` +
		`|` + noVerb + `(?:build|implement)` + stopHere +
		`|` + noVerb + `(?:start|do) (?:it|this|that|` + allOfIt + `|the work)` + stopHere +
		`|` + noVerb + `start` + stopHere +
		`|` + noVerb + `write (?:it|this|that|the code|` + allOfIt + `)` + stopHere +
		`|` + noVerb + `change ` + allOfIt + stopHere +
		`|\bwithout (?:building|implementing) (?:it|this|that|any|anything)\b` +
		`|\bwithout (?:changing|starting) ` + allOfIt + stopHere
)

var (
	planOnlyRe = regexp.MustCompile(`(?i)^[\s*_\[]*plan only[\s*_\].:]*(?:\n|$)`)
	askPlanRe  = regexp.MustCompile(`(?i)(?:^|[.!?;:,\n]\s*|\b(?:please|pls|you|we|let'?s|let’s|to|then|and|just|only|first|now|ok|okay) )plan (?:it|this|that|these|out|how|what|the|for|a|an|my|our|your|some|adding|changing|first|before)\b` +
		`|\b(?:make|write|draft|create|give me|show me|send me|come up with|propose|prepare|put together|work out|i need|i want|i'd like|i’d like) (?:me |up )?(?:(?:a|an|the|your|just|only|first|short|quick|detailed|rough|full|step-by-step|implementation|build|project|work) )*plan\b` +
		`|\b(?:just|only) (?:a |the )?plan(?:ning)?\b|\bplan only\b|\bplan(?:ning)? first\b` +
		`|` + noBuildPat)
	// askWorkRe: the plan is a step on the way or something that exists, and the work is asked for too.
	askWorkRe = regexp.MustCompile(`(?i)\bplan (?:it |this |that |out )?(?:and|then|, then) (?:then )?(?:build|do|implement|make|run|start|write|code|fix)\b|\b(?:and|then) (?:build|implement|start|run|do) (?:it|that|this)\b`)
)

// asksForPlan reports whether the owner's words ask for a plan and not, or not yet, for the work.
func asksForPlan(text string) bool {
	text = knownFenceRe.ReplaceAllString(text, "\n") // quoted code asks for nothing
	m := askPlanRe.FindString(text)
	return m != "" && (!askWorkRe.MatchString(text) || strings.Contains(strings.ToLower(m), "without") || noBuildRe.MatchString(text))
}

var noBuildRe = regexp.MustCompile(`(?i)` + noBuildPat)

// planOnlyWhy is why a plan-only task waits: what the owner said, or what the model made of it. t.mu is held.
func (t *Task) planOnlyWhy() string {
	if t.PlanMarked {
		return planMarkedHold
	}
	return planOnlyHold
}

// planOnly takes the mark off a task's text.
func planOnly(prompt string) (string, bool) {
	if loc := planOnlyRe.FindStringIndex(prompt); loc != nil && strings.TrimSpace(prompt[loc[1]:]) != "" {
		return strings.TrimSpace(prompt[loc[1]:]), true
	}
	return prompt, false
}

// goAheadRe: the owner says yes to the work itself, after a plan was asked for.
var goAheadRe = regexp.MustCompile(`(?i)\b(?:build|implement|start|do|make|run|write) (?:it|that|this|them)\b|\bgo ahead\b|\bstart (?:now|building|working)\b`)

// ownerAsksPlan looks at what the owner last asked in a chat, in a thread also at what was passed on to it. An answer
// to a question belongs to the request before it: "just plan it", "which store?", "SQLite" still asks for a plan.
func (c *Controller) ownerAsksPlan(chatID string) bool {
	ch := c.getChat(chatID)
	if ch == nil {
		return false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return asksForPlanIn(ch.Messages, c.planApproved)
}

var (
	// maybePlanRe: words that may ask for a plan or for waiting. Wide on purpose: a mark counts beside any of them.
	maybePlanRe    = regexp.MustCompile(`(?i)plan|\b(?:propos\w*|outlin\w*|draft\w*|design\w*|sketch\w*|approach\w*|suggest\w*|ideas?|steps?|options?|strateg\w*|roadmap|yet|first|before|until|till|unless|later|wait\w*|hold|pause|only|just|approv\w*|confirm\w*|review\w*|agree\w*|permission|consent|sign[- ]?off|ok|okay|go-ahead|ask|discuss\w*|think|thoughts?|consider\w*|would|could|how|show me|tell me|explain\w*|describe\w*|let me|let['’]?s see|i want to see|check with|do not|don['’]?t|not|never|without|no|preview\w*|walk|look|prior|will|what|which|see|me)\b|\?`)
	plainEnglishRe = regexp.MustCompile(`(?i)\b(?:the|and|with|to|from|that|this|should|too)\b`)
	// codeWordRe: names in code and files, which are no words of the owner's language.
	codeWordRe = regexp.MustCompile(`\S*(?:[()_/\\]|\w\.\w)\S*|` + "`[^`]*`")
	// otherTongueRe: small words of other languages in plain letters, most of them for "not", "yet", "first" and "but".
	otherTongueRe = regexp.MustCompile(`(?i)\b(?:nicht|noch|aan|toe|wat|toon|zeig|zeige|mir|mig|meg|mij|vis|visa|muestrame|montre|mostra|erst|zuerst|aber|bitte|und|der|die|das|nur|nog|niet|niets|geen|eerst|maar|het|een|de|en|ne|pas|encore|avant|mais|le|la|les|et|un|une|el|los|las|y|pero|todavia|aun|primero|antes|sin|solo|nao|ainda|mas|sem|primeiro|non|ancora|prima|ma|il|di|senza|ikke|endnu|enda|inte|bara|kun|forst|og|och|men|ei|viela|nie|jeszcze|najpierw|ale|jangan|dulu|belum|chua|dung|henuz|once|ama|nu|inca)\b`)
)

// mayWantPlan reports whether text may ask for a plan, or to wait, in words that asksForPlan does not know.
func mayWantPlan(text string) bool {
	text = knownFenceRe.ReplaceAllString(text, "\n")
	text = codeWordRe.ReplaceAllString(text, " ")
	other := strings.ContainsFunc(text, func(r rune) bool { return r > unicode.MaxASCII && unicode.IsLetter(r) })
	return other || maybePlanRe.MatchString(text) || otherTongueRe.MatchString(text) || !plainEnglishRe.MatchString(text)
}

// markCounts reports whether a model's "Plan only" stands, by what the owner last asked in the chat. It does when there
// is nothing of theirs to go by.
func (c *Controller) markCounts(chatID string) bool {
	ch := c.getChat(chatID)
	if ch == nil {
		return true
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	read := false
	may := wantsIn(ch.Messages, c.planApproved, func(s string) bool { read = true; return mayWantPlan(s) })
	return may || !read
}

// planApproved reports whether a person approved the plan of one of these tasks.
func (c *Controller) planApproved(ids []string) bool {
	return slices.ContainsFunc(ids, func(id string) bool {
		t := c.getTask(id)
		if t == nil {
			return false
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.Approved != nil && t.SelfStarted == 0
	})
}

// asksForPlanIn: approved says whether a person approved the plan of one of the tasks.
func asksForPlanIn(msgs []ChatMsg, approved func(tasks []string) bool) bool {
	return wantsIn(msgs, approved, asksForPlan)
}

// wantsIn is asksForPlanIn with its own judge of the words.
func wantsIn(msgs []ChatMsg, approved func(tasks []string) bool, wants func(text string) bool) bool {
	found, own := false, false // own: the project chat wrote by itself after this
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role != "user" {
			if own && len(m.Tasks) > 0 && approved(m.Tasks) {
				return false // they saw the plan they asked for and had it built
			}
			if found && m.Known == nil && m.Heard == nil && !asksBack(m.Text) {
				return false // answered: what is before it is another request
			}
			continue
		}
		if m.Auto != "" || len(m.Tasks) > 0 {
			continue // a report is no new request: the one before it still stands
		}
		if m.From != "" && len(m.Fwd) == 0 && i > 0 {
			own = true
			continue // nor is what the project chat says by itself
		}
		found = true
		type said struct {
			text string
			goes bool // it may say to go ahead
		}
		texts := []said{{m.Text, true}}
		if m.From != "" {
			texts = nil
			for _, f := range m.Fwd {
				texts = append(texts, said{f.Text, f.Typed})
			}
		}
		for _, s := range slices.Backward(texts) { // the newest decides: "Go ahead" after "don't build it yet"
			if wants(s.text) {
				return true
			}
			if s.goes && goAheadRe.MatchString(s.text) {
				return false
			}
		}
		if m.From != "" {
			return false
		}
	}
	return false
}

// plannerOfChoice is who plans the work that an answer starts, by the model choice of that answer: "" is the project's
// planner. A person who picked their own node, or Auto among the nodes, gets no paid plan that starts by itself. A paid
// model that was picked is the caller's (offerScope.pick).
func (c *Controller) plannerOfChoice(chatID string) string {
	ch := c.getChat(chatID)
	if ch == nil {
		return ""
	}
	ch.mu.Lock()
	pref := firstNonEmpty(ch.answerNode, ch.Node)
	ch.mu.Unlock()
	switch {
	case pref == "auto" || strings.HasPrefix(pref, chatModelPref):
		return "auto"
	case pref == "" || projectOnlyNode(pref) || pref == chatResearch:
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodes[pref] == nil {
		return "auto" // removed since
	}
	return "node:" + pref
}
