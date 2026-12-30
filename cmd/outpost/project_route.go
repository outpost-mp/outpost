package main

// Routing in the project chat. Small local models read "review the parser" as "checked" and write
// [start task]. A task writes files; a review, an investigation or an explanation belongs in a thread.
// The prompt says so with examples (routeGuidance); this file is the deterministic backstop for a
// model that writes a task anyway, and the guard against an answer with nothing in it.

import (
	"fmt"
	"regexp"
	"strings"
)

// routeGuidance opens the lead's rules in the project chat, before the task rules.
const routeGuidance = `Choose what fits the owner's message:
- A question you can answer in a few lines: answer here, with no block.
- Review, investigate, explain, compare, research or design something: start a thread. Example, "Review the parser module and write up how it handles errors":
[start thread]
Title: Parser error handling review
Brief: Review the parser module and write up how it handles errors, with examples.
[/start thread]
- Files to build, change or fix: start a task, as described next. Example, "Add a --verbose flag to the CLI".
- More for a thread that already exists ("also", "tell the X thread"): a [to thread] block, as described below.
A review is never a task: tasks write files. Always say in a line what you started.
The thread also gets the owner's message word for word, with its files. So the brief says what helps beyond it: how you read the request, what the thread has to know from this chat, what to look out for, and which other threads work on the same files. Never tell it something the owner did not say as if they had. To pass it a file attached earlier, name the file in the brief.

`

// routeGuidanceFor is the routing text for the project chat; threads do not route.
func routeGuidanceFor(main bool) string {
	if main {
		return routeGuidance
	}
	return ""
}

var (
	reviewWordRe = regexp.MustCompile(`(?i)\b(review|reviews|investigate|investigation|look (?:into|at|through|over)|analy[sz]e|analysis|explain|audit|research|compare|find out|assess|evaluate|summari[sz]e|write[- ]?up|why)\b`)
	buildWordRe  = regexp.MustCompile(`(?i)\b(add|implement|create|build|fix|change|refactor|rename|delete|remove|update|make|patch|rewrite|install|migrate|write (?:a|an|the|some) ?\w* ?(?:tests?|files?|functions?|modules?|classes|class|scripts?))\b`)
)

// reviewIntent reports whether the owner asked for a review, investigation or explanation and for no
// change to files.
func reviewIntent(msg string) bool {
	return reviewWordRe.MatchString(msg) && !buildWordRe.MatchString(msg)
}

var (
	// threadWorkRe is the narrower list: work with a report at its end, not every question with "why" or "explain" in it.
	threadWorkRe = regexp.MustCompile(`(?i)\b(review|investigate|look into|analy[sz]e|audit|research|assess|evaluate|write[- ]?up)\b`)
	answerHereRe = regexp.MustCompile(`(?i)\b(here|brief(?:ly)?|quick(?:ly)?|short(?:ly)?|one line|few (?:lines|words|sentences))\b`)
)

// threadReminder goes at the end of what the model reads when the owner asked for a review or an investigation. The rule is
// also in the system prompt, but qwen3-coder-30b read the file with its tool and then wrote the whole review in the project chat.
func threadReminder(msg string) string {
	if !reviewIntent(msg) || !threadWorkRe.MatchString(msg) || answerHereRe.MatchString(msg) || recurringRe.MatchString(msg) {
		return ""
	}
	if notNowRe.MatchString(msg) { // "tell the review thread to also ...": a start thread block to copy would open a second thread
		return "\nThe owner's message asks for a review or an investigation: work for a thread. Do not read files for it and do not write it here: answer now with one line and " +
			"the to thread block of your rules if a thread above covers it, or else the start thread block.\n"
	}
	ask := clip(strings.TrimSpace(msg), 1500)
	return "\nThe owner's message asks for a review or an investigation: work for a thread. Do not read files for it, do not write it here and do not ask what is meant. " +
		"Answer now with one line and this block, copied as it is (or the to thread block of your rules if a thread above already covers it):\n" +
		"[start thread]\nTitle: " + threadAskTitle(ask) + "\nBrief: " + ask + "\n[/start thread]\n"
}

// ownerAsk is the text of the newest message the owner wrote in chat chatID, and whether the newest
// message is instead one from Outpost (a finished thread or task): its label.
func (c *Controller) ownerAsk(chatID string) (text, auto string) {
	ch := c.getChat(chatID)
	if ch == nil {
		return "", ""
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	newest := true
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		m := ch.Messages[i]
		if m.Role == "user" && len(m.Tasks)+len(m.Threads) > 0 {
			continue // started with the Task choice, maybe while an answer was being written: nobody answers it
		}
		first := newest
		newest = false
		if m.Role != "user" {
			continue
		}
		if first && m.Auto != "" {
			if m.Status != nil && !m.Status.hasTaskResult() {
				return "", "Thread answered: " + m.Auto // a status post about threads only: routed like a thread's report
			}
			return "", m.Auto
		}
		if m.Auto == "" && m.From == "" {
			return m.Text, ""
		}
	}
	return "", ""
}

// routeBlocks fixes the actions a model wrote against what the owner asked. Task blocks answering a
// review request become threads; task blocks written in answer to a thread's report, which the
// owner never asked for, are dropped. It returns the blocks to start and a note for the owner.
func (c *Controller) routeBlocks(chatID string, asks []string, threads []threadBlock) ([]string, []threadBlock, string) {
	if len(asks) == 0 {
		return asks, threads, ""
	}
	ch := c.getChat(chatID)
	if ch == nil {
		return asks, threads, ""
	}
	if ch.parentID() != "" { // threads cannot start threads: the task runs or it does not
		if ch.reviewOnly() {
			return nil, threads, fmt.Sprintf("Did not start %s: this thread was asked for a review, not for file changes. Ask for it here if you want it.", countOf(len(asks), "task"))
		}
		return asks, threads, ""
	}
	text, auto := c.ownerAsk(chatID)
	if auto != "" {
		if strings.HasPrefix(auto, "Thread answered") || strings.HasSuffix(auto, "threads answered") {
			return nil, threads, fmt.Sprintf("Did not start %s: you had not asked for that.", countOf(len(asks), "task"))
		}
		return asks, threads, ""
	}
	if !reviewIntent(text) {
		return asks, threads, ""
	}
	moved := 0
	for _, a := range asks {
		if len(threads) >= maxChatThreads {
			break
		}
		brief := strings.TrimSpace(text)
		if a = strings.TrimSpace(a); a != "" && !strings.Contains(brief, a) {
			brief += "\n\n" + a
		}
		threads = append(threads, threadBlock{title: clip(oneLine(chatTitle(text)), 80), brief: clip(brief, maxChatMsgChars)})
		moved++
	}
	if moved == 0 {
		return asks, threads, ""
	}
	return nil, threads, "Opened a thread instead of a task: you asked for a review, not for file changes."
}

// reviewOnly reports whether a thread works on nothing but a review: its brief and everything the project chat sent
// after it ask for no change to files, and the owner has not written in the thread. A local model asked to review a
// parser started a task for "a test file that demonstrates the error handling".
func (ch *Chat) reviewOnly() bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	first := true
	for _, m := range ch.Messages {
		if m.Role != "user" || m.Auto != "" || m.Known != nil {
			continue
		}
		if m.From != threadFrom || buildWordRe.MatchString(m.asked()) || first && !reviewIntent(m.asked()) {
			return false
		}
		first = false
	}
	return !first
}

const emptyAnswerError = "the model sent an empty answer; try again or pick another model"

// paidEmptyReason says why a paid model's answer has nothing in it, from what the provider reported.
func paidEmptyReason(r *llmResponse) string {
	switch {
	case r.StopReason == "model_context_window_exceeded" || r.Cut && (r.Afford > 0 || r.ModelMax > 0):
		return "the model wrote nothing that could be used: " + cutReason(r) + "; ask for something smaller"
	case r.Cut && r.Limit > 0:
		return fmt.Sprintf("the model used up its limit of %d tokens (cut down to stay under the spending cap), thinking included, before it wrote anything; raise the cap, or ask for something smaller", r.Limit)
	case r.Cut:
		return "the model used up its whole answer limit, thinking included, before it wrote anything; ask again, or for something smaller"
	case r.StopReason == "refusal" || r.StopReason == "content_filter":
		return "the model refused to answer (" + r.StopReason + "); put it differently or pick another model"
	case len(r.Calls) > 0:
		return "the model kept asking to read files and never wrote an answer; try again or pick another model"
	case r.StopReason != "":
		return emptyAnswerError + " (it stopped with: " + clip(r.StopReason, 40) + ")"
	}
	return emptyAnswerError
}

// guardEmptyAnswer marks an answer with nothing in it (no text, no task, thread, research, offer
// or code run) as failed, so the chat offers a retry instead of showing a blank message.
func guardEmptyAnswer(m *ProjectChatMsg, runs int) {
	if m.Error == "" && strings.TrimSpace(m.Text) == "" && len(m.Tasks) == 0 && len(m.Threads) == 0 &&
		m.research == "" && m.Offer == nil && len(m.Schedules) == 0 && runs == 0 {
		m.Error = emptyAnswerError
	}
}
