package main

// Work that a small model leaves in the chat: a plan that it writes as an answer where a task was asked for, and one more
// question after "Go ahead". Nobody can approve a text, and nothing is built from it. As with a start that is only
// claimed (project_say_start.go), the model is asked once more; when it starts nothing again, Outpost starts the task
// with the owner's own words. All that makes a plan wait still counts, also that a program's "Go ahead" answers no
// question for the owner (openAsk).
//
// And approvals that a model makes up: Outpost says itself which plans wait (notApprovedNote).

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	planTaskAgain = "The owner asked for a plan of work on this project, and your answer has no block, so there is no plan they can approve. " +
		"Write your answer again, short, with a [start task] block whose first line is \"Plan only\": the cluster then makes the plan and it waits for the owner. " +
		"If they did not ask for work on the project's files to be planned, write the same answer again."
	goAheadAgain = "The owner told you to go ahead, and your answer asks another question and has no block, so nothing was started. " +
		"Write your answer again and include the [start task] block now, with everything the owner said about this work. For what is still open choose the sensible default and name it in the block. " +
		"Only if no work on the project is meant, write the same answer again."
	planTaskNote = "You asked for a plan and the model only wrote one in the chat, so Outpost started a task with your own words. Its plan waits for you."
	goAheadNote  = "You said to go ahead and the model started nothing, also when asked again, so Outpost started a task with your own words."
)

var (
	// planWorkRe: a sentence that orders a plan of some work, by its verb.
	planWorkRe = regexp.MustCompile(`(?i)^(?:(?:please|pls|now|then|next|also|first|ok(?:ay)?|(?:can|could|would|will) you|i(?:['’]d| would) like you to|i (?:want|need) you to|let['’]?s)[\s,:]+)*(?:plan (?:how|the|a|an|my|our|adding|changing|out)\b|(?:make|write|draft|create|prepare|give me|show me) (?:me )?(?:(?:a|an|the|short|quick|detailed|rough|implementation) )*plan\b)`)
	// goNowRe: they want the work itself, now.
	goNowRe    = regexp.MustCompile(`(?i)\bgo ahead\b|\bstart (?:now|building|working|it)\b|\b(?:build|implement) (?:it|that|this)\b`)
	holdBackRe = regexp.MustCompile(`(?i)\b(?:not|don['’]?t|never|before|until|unless|once|if)\b`)
	// approvedRe: something is said to be approved. Whether that is so is not judged: the line it leads to is true anyway.
	approvedRe = regexp.MustCompile(`(?i)\b(?:approved|you (?:have )?(?:ok|okay|sign)(?:'|e)?d)\b`)
)

// nextAsk is what an answer that started nothing is asked once more, and how Outpost then starts the work itself.
type nextAsk struct {
	prompt string
	own    func(text, again string) (string, string) // the answer to go on with, and a note when it starts something
}

// askAgain says what the model is asked once more after its answer, nil when the answer can stand.
func (c *Controller) askAgain(chatID, text string) *nextAsk {
	owner, _ := c.ownerAsk(chatID)
	if owner == "" || holdsStart(owner, text) {
		return nil
	}
	if ids, _, tasks, _ := c.earlierWork(chatID); len(ids)+len(tasks) > 0 { // Regenerate starts no work a second time
		return nil
	}
	if claimsStart(text) {
		return &nextAsk{sayStartAgain, func(text, again string) (string, string) { return c.startOwnWords(chatID, text, again) }}
	}
	if !c.isMainChat(chatID) {
		return nil
	}
	switch {
	case goNowRe.MatchString(owner) && !holdBackRe.MatchString(owner) && !asksForPlan(owner) && asksBack(text) && askFirst(owner) == "":
		return &nextAsk{goAheadAgain, func(text, _ string) (string, string) {
			asked := c.unstartedPlanAsk(chatID)
			if asked == "" {
				return text, ""
			}
			return startBlock(asked), goAheadNote // its question goes: the planner asks what it has to know
		}}
	case asksForPlan(owner) && ordersPlan(owner) && !asksBack(text) && !unreadBlock(text):
		return &nextAsk{planTaskAgain, func(text, _ string) (string, string) {
			if !plainOrder(owner, planWorkRe) {
				return text, ""
			}
			return strings.TrimSpace(text) + "\n\n" + startBlock("Plan only\n"+strings.TrimSpace(owner)), planTaskNote
		}}
	}
	return nil
}

func startBlock(s string) string { return "[start task]\n" + s + "\n[/start task]" }

func ordersPlan(s string) bool { return slices.ContainsFunc(saidSentences(s), planWorkRe.MatchString) }

// unstartedPlanAsk is the request for the planner after "Go ahead": the plan the owner had asked for in the project chat,
// for which nothing was started since, with what they said after it and the question each of those followed. "" without
// one that can be understood by itself.
func (c *Controller) unstartedPlanAsk(chatID string) string {
	ch := c.getChat(chatID)
	if ch == nil {
		return ""
	}
	ch.mu.Lock()
	msgs := slices.Clone(ch.Messages)
	ch.mu.Unlock()
	var later []string
	for i, m := range slices.Backward(msgs) {
		if len(m.Tasks)+len(m.Threads) > 0 || m.Outside || m.Auto != "" || m.Status != nil {
			return "" // something was started, or came in between: what "go ahead" is for is not sure
		}
		if m.Role != "user" {
			continue
		}
		text := strings.TrimSpace(m.Text)
		if m.From != "" || text == "" || strings.Contains(text, "[") || strings.Contains(text, "```") {
			return ""
		}
		if ordersPlan(text) {
			if !plainOrder(text, planWorkRe) || len(later) == 0 {
				return ""
			}
			slices.Reverse(later)
			return "The owner asked for this plan:\n" + text + "\n\nThen they said to do the work:\n" + strings.Join(later, "\n")
		}
		line := "- " + oneLine(text)
		if i > 0 && msgs[i-1].Role == "assistant" && asksBack(msgs[i-1].Text) {
			line += fmt.Sprintf(" (after they were asked: %s)", oneLine(questionText(msgs[i-1])))
		}
		if later = append(later, clip(line, 1000)); len(later) > 4 {
			return ""
		}
	}
	return ""
}

// notApprovedNote goes above an answer that speaks of approved plans while some wait: which those are. The caller holds
// no lock.
func (c *Controller) notApprovedNote(p *Project, uid, text string) string {
	if masked, _ := maskQuoted(text); !approvedRe.MatchString(masked) {
		return ""
	}
	var names []string
	total := 0
	for _, t := range c.projectTasks(p, uid) {
		out := c.taskOutside(t)
		t.mu.Lock()
		name, waits := t.planNameLocked(), t.Status == "awaiting_approval"
		t.mu.Unlock()
		if !waits {
			continue
		}
		if total++; !out && len(names) < 5 { // words from outside are not quoted
			names = append(names, `"`+mdPlain(clip(oneLine(name), 60))+`"`)
		}
	}
	switch more := total - len(names); {
	case total == 0:
		return ""
	case len(names) == 0:
		names = []string{countNoun(more, "plan", "plans")}
	case more > 0:
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return "**Not approved by you yet:** " + strings.Join(names, ", ") + ". Nothing of it is built before you approve it."
}

// approvalFactLocked tells the model who approved a task's plan. t.mu is held.
func (t *Task) approvalFactLocked() string {
	switch {
	case t.Status == "awaiting_approval":
		return ", its plan is NOT approved and nothing of it is built"
	case t.Approved != nil && t.SelfStarted == t.Round:
		return ", started by itself, the owner approved no plan"
	}
	return ""
}
